# Step 2 — Persistence with Postgres and GORM

Date: 2026-09-05
Status: approved, not yet implemented

## Goal

Replace the in-memory URL repository with PostgreSQL via GORM, and implement the
`migrate` command. Satisfies the Snapp onboarding "Step 2 — Adding Database,
Configuration, and Commands" task.

## Scope

### Already satisfied by step 1 and the cobra restructure

These are listed in the task description but need no further work:

- Viper configuration with defaults, YAML file, `APP_` env prefix, and validation
- Cobra command tree (`root`, `serve`)
- `serve` with an optional `--port` that falls back to the config value
- Graceful handling of a missing config file (`errors.As` on
  `viper.ConfigFileNotFoundError`; defaults still apply)

### In scope

- Postgres running locally in Docker
- `URLModel` gains `CreatedAt` and GORM mapping
- `DatabaseConfig` in Viper, with validation
- `internal/db` package: open, configure pool, ping
- `internal/repository/url_postgres.go`: GORM implementation of `URLRepository`
- `cmd/migrate.go`: create tables if absent
- Fail-fast startup when the database is unreachable
- `MemoryURLRepo` retained as a test double

### Out of scope

Deliberately excluded to avoid scope creep. None are in the task description:

- Link expiry
- Hit/redirect counting
- Uniqueness constraint on `long_url`
- Versioned migrations (`golang-migrate` or similar)
- `docker-compose.yml` (belongs with dockerising the app, a later step)

## Key decisions

| Decision | Choice | Why |
| --- | --- | --- |
| Database | PostgreSQL 17 | Allowed by the task; already familiar from Taskly |
| How it runs | Docker container | Disposable, closer to how it will deploy |
| ORM | GORM | Required by the task |
| Primary key | `code` | Natural key; every read is by code, so no surrogate needed |
| `long_url` uniqueness | None | Shortening the same URL twice mints a new code |
| Startup with DB down | Fail fast, exit non-zero | A shortener without a database cannot serve; pretending to be healthy is a lie |
| Config shape | Discrete fields, not a DSN | Each value independently validatable and env-overridable |
| Password | Env var only, never in YAML | `internal/config/config.yaml` is committed |
| Connection code location | `internal/db` | Separates "how we connect" from "how we query" |
| `sslmode` type | String, validated against libpq's six values | Not a boolean; a bool cannot express `require` vs `verify-full`, and that distinction is the security |
| Who sets `CreatedAt` | The service, not GORM | Keeps both repository implementations identical and the timestamp testable |
| Memory repo | Keep | Becomes the test double for service-layer tests |

## Architecture

The `URLRepository` interface already exists and does not change:

```go
type URLRepository interface {
    Save(ctx context.Context, u model.URLModel) error
    GetByCode(ctx context.Context, code string) (model.URLModel, error)
}
```

Because service and handler depend on that interface rather than on
`MemoryURLRepo`, **neither layer changes at all**. The swap happens in one place:
the constructor call in `runServe`.

```
cmd/serve.go ──> internal/db.Open(cfg.Database) ──> *gorm.DB
                                                      │
                          repository.NewPostgresURLRepo(db)
                                                      │
                          service.NewURLService(repo, cfg.Service)
                                                      │
                          handler.NewURLHandler(svc, cfg.Server.BaseURL)
```

### Files

New:

| File | Responsibility |
| --- | --- |
| `internal/db/db.go` | Open GORM, apply pool settings, ping with timeout |
| `internal/repository/url_postgres.go` | `URLRepository` backed by GORM |
| `cmd/migrate.go` | `migrate` command |

Changed:

| File | Change |
| --- | --- |
| `internal/model/url.go` | Add `CreatedAt`, GORM tags, `TableName()` |
| `internal/config/config.go` | Add `DatabaseConfig`, defaults, validation |
| `internal/config/config.yaml` | Add `database` block (no password) |
| `cmd/serve.go` | Open DB, build the Postgres repo, close on shutdown |

Unchanged: `internal/service/url.go`, `internal/handler/url.go`,
`internal/repository/url.go` (interface and memory implementation).

## Schema

```
urls
  code        text        primary key
  long_url    text        not null
  created_at  timestamptz not null
```

`code` is the primary key, which gives the uniqueness that `Shorten`'s
collision-retry loop depends on. When two concurrent requests generate the same
code, the second insert fails on the primary key. The repository must translate
that specific failure into `repository.ErrExists` so the existing retry loop
still works — see Error mapping.

### Model notes

Two GORM behaviours to handle explicitly:

**Table naming.** GORM pluralises and snake_cases the struct name, so `URLModel`
would map to `url_models`. Implement `TableName() string` returning `"urls"`.

**`CreatedAt` is set by the service, not by GORM.** `Shorten` populates
`CreatedAt: time.Now()` when it builds the model, before calling `Save`.

GORM would do this for free — a field named exactly `CreatedAt` is
auto-populated on insert — but relying on that convention causes two problems
here:

1. `Save` takes the model **by value**. GORM's `Create` writes the generated
   timestamp into the struct it is given, so the repository would mutate only
   its own copy. The caller's model keeps a zero `CreatedAt`, and anything that
   later surfaces the timestamp reports `0001-01-01T00:00:00Z`.
2. `MemoryURLRepo` knows nothing of GORM conventions, so it would leave
   `CreatedAt` zero while the Postgres repo populated it. Since the memory
   implementation is deliberately kept as the *test double*, tests would
   exercise different behaviour from production.

Setting it in the service makes both implementations behave identically, keeps
`Save` taking a value, keeps the model free of persistence behaviour, and makes
the timestamp testable (inject a clock and you can assert on it).

The field stays named `CreatedAt`. GORM's convention only fires when the field
is the zero value, so an explicitly-set timestamp is left alone — there is
nothing to fight.

## Configuration

```yaml
database:
  host: localhost
  port: 5432
  user: postgres
  name: shortener
  sslmode: disable
  max_open_conns: 25
  max_idle_conns: 5
  conn_max_lifetime: 300
```

`conn_max_lifetime` is an `int` count of seconds, matching the existing
`server.shutdown_timeout` style.

### Password

Supplied only as `APP_DATABASE_PASSWORD`. There is no `password` key in the YAML.

Viper trap: `AutomaticEnv` resolves a key only if Viper already knows it exists.
A key with no default and no YAML entry can unmarshal to empty. Add
`v.SetDefault("database.password", "")` (or an explicit `v.BindEnv`) and verify
by running with the variable set, rather than assuming.

### Validation

Added to the existing `validate()`:

- `host` non-empty
- `port` in 1..65535
- `name` non-empty
- `sslmode` one of `disable`, `allow`, `prefer`, `require`, `verify-ca`,
  `verify-full` — libpq's six-value enum, passed straight through by the driver.
  It is not a boolean: `sslmode=false` is rejected as an invalid value, not
  interpreted as "off". `require` encrypts but verifies nothing; `verify-full`
  is the one that authenticates the server.
- `max_open_conns` > 0
- `max_idle_conns` >= 0
- `max_idle_conns` <= `max_open_conns`
- `conn_max_lifetime` > 0

Deliberately **not** validated: password non-empty. An empty password is valid
for local trust authentication, so rejecting it would be wrong.

## `internal/db`

One exported function that both commands use:

```go
func Open(cfg config.DatabaseConfig) (*gorm.DB, error)
```

Steps, in order:

1. Build the DSN from the discrete config fields.
2. `gorm.Open` with the Postgres driver.
3. Retrieve the underlying `*sql.DB` via `gormDB.DB()`.
4. Apply `SetMaxOpenConns`, `SetMaxIdleConns`, `SetConnMaxLifetime`.
5. `PingContext` with a short timeout.

Step 5 is the one that matters. `gorm.Open` can succeed against a dead server —
without an explicit ping, a "fail fast" startup silently isn't one, and the
failure surfaces on the first request instead.

## Commands

### `migrate`

Opens the database, runs GORM `AutoMigrate` for the URL model, logs the result,
exits. Non-zero exit if the database is unreachable.

`AutoMigrate` adds tables, columns, and indexes but never drops or destructively
alters, and keeps no version history or down-migrations. It satisfies the task
requirement ("create necessary tables if they don't already exist") and is the
right choice here, but it is not a production migration tool.

### `serve`

Unchanged except for wiring: open the database, build the Postgres repository
instead of the memory one, and close the pool during shutdown alongside the
existing `server.Shutdown`.

On open failure: log the error and exit non-zero. Do not start the HTTP server.

## Error mapping

The service layer already distinguishes `repository.ErrExists` from other
failures, and its retry loop depends on that distinction. The Postgres
repository must preserve it:

| Database condition | Repository returns |
| --- | --- |
| Primary key violation on `code` (SQLSTATE 23505) | `repository.ErrExists` |
| No row for the requested code | `repository.ErrNotFound` |
| Anything else | Wrapped error |

GORM surfaces a missing row as `gorm.ErrRecordNotFound`; translate it rather
than letting it leak upward, so the handler's `mapError` keeps working
unchanged.

Duplicate-key detection is the subtle one. Matching on error text is brittle.
Prefer `errors.As` against `*pgconn.PgError` and compare `Code == "23505"`.

## Testing

- Service-layer tests use `MemoryURLRepo`. No container required. This is why
  the memory implementation is kept.
- Repository tests against the real container are **out of scope for this
  step**. Integration testing is its own topic and deserves its own pass.
- Manual verification is the acceptance check for this step:
  1. `go run . migrate` creates the `urls` table; confirm in psql.
  2. `go run . serve` starts and logs a successful connection.
  3. `POST /api/v1/urls` returns a code; the row appears in `urls`.
  4. Following the short URL redirects to the long one.
  5. Stop the container, run `go run . serve`, confirm it exits non-zero
     rather than starting.

## Local environment

Already provisioned:

```
container   urlshortener-pg   (postgres:17-alpine, --restart unless-stopped)
address     127.0.0.1:5432    (localhost only)
database    shortener
user        postgres
volume      urlshortener-pgdata
```

Read the generated password with:

```
docker exec urlshortener-pg printenv POSTGRES_PASSWORD
```

Open a psql shell with:

```
docker exec -it urlshortener-pg psql -U postgres -d shortener
```

## Risks

| Risk | Mitigation |
| --- | --- |
| `gorm.Open` succeeds against a dead server | Explicit `PingContext` in `db.Open` |
| Viper leaves the password empty | `SetDefault` for the key; verify by running |
| GORM maps to table `url_models` | `TableName()` returning `"urls"` |
| Duplicate-key error not mapped, breaking the retry loop | `errors.As` on `*pgconn.PgError`, code `23505` |
| `go.mod` regains unused DB dependencies | `go mod tidy` after the driver is genuinely imported |
