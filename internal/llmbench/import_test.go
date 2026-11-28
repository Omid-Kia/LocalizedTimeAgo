package llmbench

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const importToken = "0123456789abcdef"

// importHandler builds a handler whose judge never answers (so uploads are graded by tests only), backed by a
// mocked database that accepts any write and returns no cached references.
func importHandler(t *testing.T) (*echo.Echo, *Handler) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	sqlDB, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	mock.MatchExpectationsInOrder(false)
	for range 40 {
		mock.ExpectBegin()
		mock.ExpectExec(".*").WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectQuery(".*").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
		mock.ExpectCommit()
	}
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB, PreferSimpleProtocol: true}),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)

	cfg := Config{
		AccessToken: importToken, Judge: "snapp:anthropic/claude-opus-5.5", GoBin: "go", WorkDir: os.TempDir(),
		Providers: []Provider{{Name: "snapp", BaseURL: srv.URL, APIKey: "k"}},
	}
	h, err := New(t.Context(), cfg, db)
	require.NoError(t, err)
	e := echo.New()
	h.Register(e)
	return e, h
}

func postImport(t *testing.T, e *echo.Echo, token string, f any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(f)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, Path+"/api/quality/import", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set(TokenHeader, token)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

// codeTaskFile is a bench file with one failed answer to the first code task the server ships.
func codeTaskFile(t *testing.T, h *Handler) BenchFile {
	t.Helper()
	for _, task := range h.tasks {
		if task.Kind == KindCode {
			return BenchFile{
				Version: BenchFileVersion,
				Tasks:   []BenchTask{{ID: task.ID, Hash: TaskHash(task)}},
				Answers: []BenchAnswer{{Model: "local:m1", Task: task.ID, Err: "quota exceeded"}},
			}
		}
	}
	t.Fatal("no code task")
	return BenchFile{}
}

func TestImportRejectsVersion(t *testing.T) {
	e, h := importHandler(t)
	f := codeTaskFile(t, h)
	f.Version = 2
	rec := postImport(t, e, importToken, f)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "version")
}

func TestImportRejectsEmpty(t *testing.T) {
	e, _ := importHandler(t)
	rec := postImport(t, e, importToken, BenchFile{Version: BenchFileVersion})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "no answers")
}

func TestImportRequiresToken(t *testing.T) {
	e, h := importHandler(t)
	rec := postImport(t, e, "", codeTaskFile(t, h))
	require.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestImportBusy(t *testing.T) {
	e, h := importHandler(t)
	require.True(t, h.engine.TryLock())
	defer h.engine.Unlock()
	rec := postImport(t, e, importToken, codeTaskFile(t, h))
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), "already in progress")
}

func TestImportOK(t *testing.T) {
	e, h := importHandler(t)
	rec := postImport(t, e, importToken, codeTaskFile(t, h))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var out struct {
		ID       string   `json:"id"`
		Answers  int      `json:"answers"`
		Grading  Grading  `json:"grading"`
		Warnings []string `json:"warnings"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.NotEmpty(t, out.ID)
	require.Equal(t, 1, out.Answers)
	require.Equal(t, GradeTests, out.Grading.Mode)
}

func TestPageStartsWithDoctype(t *testing.T) {
	s := string(page)
	require.True(t, strings.HasPrefix(s, "<!doctype html>"), "page must start with the doctype, got %q", s[:min(len(s), 60)])
	script := strings.Index(s, "<script>")
	require.Positive(t, script)
	require.Greater(t, strings.Index(s, "const localTag"), script, "localTag must be defined inside the page script")
}

// TestImportHeartbeat checks that a slow import keeps the connection alive with whitespace before its JSON reply.
func TestImportHeartbeat(t *testing.T) {
	old := importHeartbeat
	importHeartbeat = 20 * time.Millisecond
	t.Cleanup(func() { importHeartbeat = old })
	e, h := importHandler(t)
	f := codeTaskFile(t, h)
	f.Answers[0] = BenchAnswer{Model: "local:m1", Task: f.Tasks[0].ID, Answer: "```go\npackage solution\n```"}
	rec := postImport(t, e, importToken, f)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.True(t, strings.HasPrefix(body, " "), "expected heartbeat whitespace before the reply")
	var out struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(body)), &out))
	require.NotEmpty(t, out.ID)
}

// TestImportNothingGradable reports the failure in the body once grading has started.
func TestImportNothingGradable(t *testing.T) {
	e, h := importHandler(t)
	f := codeTaskFile(t, h)
	f.Tasks[0].Hash = "stale"
	rec := postImport(t, e, importToken, f)
	var out struct {
		Error    string   `json:"error"`
		Warnings []string `json:"warnings"`
	}
	require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(rec.Body.String())), &out))
	require.Contains(t, out.Error, "none of the answers could be graded")
	require.NotEmpty(t, out.Warnings)
}
