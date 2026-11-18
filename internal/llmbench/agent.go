package llmbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Agent modes.
const (
	ModePropose = "propose"
	ModeAuto    = "auto"
)

const (
	pingTimeout   = 90 * time.Second
	pingWorkers   = 8
	agentTick     = time.Minute
	historyKeep   = 50
	agentWorkers  = 6
	defaultTasks  = "02-lru,05-parallel-map,06-fix-search,08-retry,10-fix-race,12-write-tests,13-review-sql,14-goroutine-leak"
	defaultPinned = "snapp/anthropic/claude-opus-5.5"
)

// AgentConfig controls the scheduled health checks, benchmarks and combo updates.
type AgentConfig struct {
	Enabled     bool          `json:"enabled"`
	Provider    string        `json:"provider"`
	Combo       string        `json:"combo"`
	Size        int           `json:"size"`
	Pinned      string        `json:"pinned"`
	Mode        string        `json:"mode"`
	HealthEvery time.Duration `json:"-"`
	BenchDay    time.Weekday  `json:"-"`
	BenchHour   int           `json:"-"`
	BenchMinute int           `json:"-"`
	Tasks       []string      `json:"tasks"`
	Password    string        `json:"-"`
}

// AgentConfigFromEnv reads LLMBENCH_AGENT_* settings.
func AgentConfigFromEnv() (AgentConfig, error) {
	c := AgentConfig{
		Enabled:  os.Getenv("LLMBENCH_AGENT_ENABLED") == "true",
		Provider: getenv("LLMBENCH_AGENT_PROVIDER", "9router"),
		Combo:    getenv("LLMBENCH_AGENT_COMBO", "snapp-combo"),
		Pinned:   getenv("LLMBENCH_AGENT_PINNED", defaultPinned),
		Mode:     getenv("LLMBENCH_AGENT_MODE", ModePropose),
		Tasks:    splitList(getenv("LLMBENCH_AGENT_TASKS", defaultTasks), 64),
		Password: os.Getenv("LLMBENCH_NINEROUTER_PASSWORD"),
	}
	size, err := strconv.Atoi(getenv("LLMBENCH_AGENT_SIZE", "5"))
	if err != nil || size < 1 {
		return c, fmt.Errorf("LLMBENCH_AGENT_SIZE must be a positive number")
	}
	c.Size = size
	if c.HealthEvery, err = time.ParseDuration(getenv("LLMBENCH_AGENT_HEALTH_EVERY", "1h")); err != nil || c.HealthEvery < time.Minute {
		return c, fmt.Errorf("LLMBENCH_AGENT_HEALTH_EVERY must be a duration of at least 1m")
	}
	if c.BenchDay, c.BenchHour, c.BenchMinute, err = parseWeekly(getenv("LLMBENCH_AGENT_BENCHMARK", "sat 03:00")); err != nil {
		return c, err
	}
	if c.Mode != ModePropose && c.Mode != ModeAuto {
		return c, fmt.Errorf("LLMBENCH_AGENT_MODE must be %q or %q", ModePropose, ModeAuto)
	}
	return c, nil
}

func parseWeekly(s string) (time.Weekday, int, int, error) {
	days := map[string]time.Weekday{"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
		"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday}
	day, hm, ok := strings.Cut(strings.ToLower(strings.TrimSpace(s)), " ")
	wd, okDay := days[day]
	t, err := time.Parse("15:04", strings.TrimSpace(hm))
	if !ok || !okDay || err != nil {
		return 0, 0, 0, fmt.Errorf("LLMBENCH_AGENT_BENCHMARK %q must look like \"sat 03:00\"", s)
	}
	return wd, t.Hour(), t.Minute(), nil
}

// nextWeekly returns the first scheduled time strictly after from.
func nextWeekly(from time.Time, day time.Weekday, hour, minute int) time.Time {
	t := time.Date(from.Year(), from.Month(), from.Day(), hour, minute, 0, 0, from.Location())
	for t.Weekday() != day || !t.After(from) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}

// HealthResult is one model's health check.
type HealthResult struct {
	Model string  `json:"model"`
	OK    bool    `json:"ok"`
	Secs  float64 `json:"secs,omitempty"`
	Err   string  `json:"err,omitempty"`
}

// HealthReport is the latest health check of all chat models.
type HealthReport struct {
	At      time.Time      `json:"at"`
	Results []HealthResult `json:"results"`
}

// Ranking is the outcome of the latest scheduled benchmark.
type Ranking struct {
	At     time.Time    `json:"at"`
	RunID  string       `json:"runId"`
	Scores []ModelScore `json:"scores"`
}

// Proposal is a combo change waiting for approval.
type Proposal struct {
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
	From   []string  `json:"from"`
	To     []string  `json:"to"`
}

// Change is one proposed or applied combo change.
type Change struct {
	Proposal
	Applied bool   `json:"applied"`
	By      string `json:"by"`
	Err     string `json:"err,omitempty"`
}

// AgentState is a key/value row holding the agent's persisted state as JSON.
type AgentState struct {
	Key       string `gorm:"primaryKey;size:32"`
	Value     string `gorm:"type:jsonb"`
	UpdatedAt time.Time
}

// TableName keeps benchmark tables apart from application tables.
func (AgentState) TableName() string { return "llmbench_agent_state" }

// Agent runs scheduled health checks and benchmarks and keeps a 9router combo filled with the best models.
type Agent struct {
	cfg       AgentConfig
	judge     string
	providers *Providers
	engine    *Engine
	store     *Store
	db        *gorm.DB
	admin     *RouterAdmin
	mu        sync.Mutex
	running   string
	lastErr   string
}

// NewAgent wires the agent; admin may be nil when the provider is not a 9router.
func NewAgent(cfg AgentConfig, judge string, p *Providers, e *Engine, s *Store, db *gorm.DB, admin *RouterAdmin) *Agent {
	return &Agent{cfg: cfg, judge: judge, providers: p, engine: e, store: s, db: db, admin: admin}
}

// Start runs the scheduler until ctx is done.
func (a *Agent) Start(ctx context.Context) {
	go func() {
		t := time.NewTicker(agentTick)
		defer t.Stop()
		for {
			a.tick(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

func (a *Agent) tick(ctx context.Context) {
	var h HealthReport
	a.load(ctx, "health", &h)
	if time.Since(h.At) >= a.cfg.HealthEvery {
		a.run(ctx, "health", a.health)
	}
	var last time.Time
	a.load(ctx, "lastBenchmark", &last)
	if last.IsZero() {
		last = time.Now()
		a.save(ctx, "lastBenchmark", last)
	}
	if !time.Now().Before(a.NextBenchmark(last)) {
		a.run(ctx, "benchmark", a.benchmark)
	}
}

// NextBenchmark is the first scheduled benchmark after last.
func (a *Agent) NextBenchmark(last time.Time) time.Time {
	return nextWeekly(last, a.cfg.BenchDay, a.cfg.BenchHour, a.cfg.BenchMinute)
}

// Trigger starts a job in the background; it returns false when another agent job is running.
func (a *Agent) Trigger(ctx context.Context, job string) bool {
	fn := map[string]func(context.Context) error{"health": a.health, "benchmark": a.benchmark}[job]
	if fn == nil {
		return false
	}
	a.mu.Lock()
	busy := a.running != ""
	a.mu.Unlock()
	if busy {
		return false
	}
	go a.run(context.WithoutCancel(ctx), job, fn)
	return true
}

func (a *Agent) run(ctx context.Context, job string, fn func(context.Context) error) {
	a.mu.Lock()
	if a.running != "" {
		a.mu.Unlock()
		return
	}
	a.running = job
	a.mu.Unlock()
	start := time.Now()
	err := fn(ctx)
	a.mu.Lock()
	a.running = ""
	a.lastErr = ""
	if err != nil {
		a.lastErr = fmt.Sprintf("%s failed: %v", job, err)
	}
	a.mu.Unlock()
	log := logrus.WithFields(logrus.Fields{"job": job, "took": time.Since(start).Round(time.Second).String()})
	if err != nil {
		log.WithError(err).Error("llmbench agent: job failed")
		return
	}
	log.Info("llmbench agent: job done")
}

func (a *Agent) health(ctx context.Context) error {
	c, ok := a.providers.Client(a.cfg.Provider)
	if !ok {
		return fmt.Errorf("agent provider %q is not configured", a.cfg.Provider)
	}
	infos, err := c.ListModelInfo(ctx)
	if err != nil {
		return fmt.Errorf("list models: %w", err)
	}
	var chat []string
	for _, m := range infos {
		if m.IsChat() {
			chat = append(chat, m.ID)
		}
	}
	results := make([]HealthResult, len(chat))
	pool(ctx, len(chat), pingWorkers, func(i int) {
		secs, err := c.Ping(ctx, chat[i], pingTimeout)
		results[i] = HealthResult{Model: chat[i], OK: err == nil, Secs: secs}
		if err != nil {
			results[i].Err = err.Error()
		}
	})
	report := HealthReport{At: time.Now(), Results: results}
	a.save(ctx, "health", report)
	return a.reconcile(ctx, "health check")
}

func (a *Agent) benchmark(ctx context.Context) error {
	a.save(ctx, "lastBenchmark", time.Now())
	if err := a.health(ctx); err != nil {
		return fmt.Errorf("health check before benchmark: %w", err)
	}
	if !a.engine.TryLock() {
		return errors.New("a quality run is already in progress")
	}
	defer a.engine.Unlock()
	var h HealthReport
	a.load(ctx, "health", &h)
	var models []string
	for _, r := range h.Results {
		if r.OK && r.Model != a.cfg.Pinned {
			models = append(models, a.cfg.Provider+":"+r.Model)
		}
	}
	if len(models) == 0 {
		return errors.New("no healthy models to benchmark")
	}
	models = append(models, a.judge)
	tasks, results := a.engine.Run(ctx, models, a.cfg.Tasks, agentWorkers, 1, func(string, any) {})
	data := map[string]any{"at": time.Now().Format(time.DateTime), "judge": a.judge, "repeats": 1, "agent": true, "tasks": tasks, "results": results}
	id, err := a.store.SaveRun(ctx, RunQuality, map[string]any{"models": len(models), "tasks": len(tasks), "repeats": 1, "agent": true}, data)
	if err != nil {
		return err
	}
	var scores []ModelScore
	for _, s := range ScoreModels(results, a.judge) {
		if s.Model != a.judge {
			scores = append(scores, s)
		}
	}
	a.save(ctx, "ranking", Ranking{At: time.Now(), RunID: id, Scores: scores})
	return a.reconcile(ctx, "weekly benchmark")
}

// Desired builds the combo the agent wants: the pinned model first when healthy, then the best healthy models.
func (a *Agent) Desired(r Ranking, h HealthReport) []string {
	healthy := map[string]bool{}
	for _, x := range h.Results {
		if x.OK {
			healthy[x.Model] = true
		}
	}
	var out []string
	if a.cfg.Pinned != "" && healthy[a.cfg.Pinned] {
		out = append(out, a.cfg.Pinned)
	}
	prefix := a.cfg.Provider + ":"
	for _, s := range r.Scores {
		m := strings.TrimPrefix(s.Model, prefix)
		if len(out) >= a.cfg.Size+boolInt(a.cfg.Pinned != "" && healthy[a.cfg.Pinned]) {
			break
		}
		if healthy[m] && m != a.cfg.Pinned && !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	return out
}

func (a *Agent) reconcile(ctx context.Context, reason string) error {
	var r Ranking
	var h HealthReport
	a.load(ctx, "ranking", &r)
	a.load(ctx, "health", &h)
	if len(r.Scores) == 0 || !a.admin.Configured() {
		return nil
	}
	desired := a.Desired(r, h)
	if len(desired) < min(a.cfg.Size, len(r.Scores)) {
		return fmt.Errorf("only %d healthy ranked models, combo left unchanged", len(desired))
	}
	combo, err := a.admin.Combo(ctx, a.cfg.Combo)
	if err != nil {
		return err
	}
	if slices.Equal(combo.Models, desired) {
		a.clear(ctx, "proposal")
		return nil
	}
	p := Proposal{At: time.Now(), Reason: reason, From: combo.Models, To: desired}
	if a.Mode(ctx) == ModeAuto {
		return a.apply(ctx, p, "agent")
	}
	a.save(ctx, "proposal", p)
	a.record(ctx, Change{Proposal: p, By: "agent"})
	return nil
}

// ApplyProposal writes the pending proposal to 9router.
func (a *Agent) ApplyProposal(ctx context.Context) error {
	var p Proposal
	if !a.load(ctx, "proposal", &p) || len(p.To) == 0 {
		return errors.New("no pending proposal")
	}
	return a.apply(ctx, p, "user")
}

func (a *Agent) apply(ctx context.Context, p Proposal, by string) error {
	combo, err := a.admin.Combo(ctx, a.cfg.Combo)
	if err == nil {
		p.From = combo.Models
		err = a.admin.SetModels(ctx, combo.ID, p.To)
	}
	ch := Change{Proposal: p, Applied: err == nil, By: by}
	if err != nil {
		ch.Err = err.Error()
	} else {
		a.clear(ctx, "proposal")
	}
	a.record(ctx, ch)
	return err
}

// Mode returns the current apply mode; the page can override the configured default.
func (a *Agent) Mode(ctx context.Context) string {
	var m string
	if a.load(ctx, "mode", &m) && (m == ModePropose || m == ModeAuto) {
		return m
	}
	return a.cfg.Mode
}

// SetMode switches between proposing and applying combo changes.
func (a *Agent) SetMode(ctx context.Context, mode string) error {
	if mode != ModePropose && mode != ModeAuto {
		return fmt.Errorf("mode must be %q or %q", ModePropose, ModeAuto)
	}
	a.save(ctx, "mode", mode)
	return nil
}

// Status is everything the page shows about the agent.
func (a *Agent) Status(ctx context.Context) map[string]any {
	var h HealthReport
	var r Ranking
	var p Proposal
	var hist []Change
	var last time.Time
	a.load(ctx, "health", &h)
	a.load(ctx, "ranking", &r)
	hasProposal := a.load(ctx, "proposal", &p)
	a.load(ctx, "history", &hist)
	a.load(ctx, "lastBenchmark", &last)
	a.mu.Lock()
	running, lastErr := a.running, a.lastErr
	a.mu.Unlock()
	out := map[string]any{
		"enabled": true, "config": a.cfg, "mode": a.Mode(ctx), "judge": a.judge,
		"schedule":      fmt.Sprintf("every %s at %02d:%02d", a.cfg.BenchDay, a.cfg.BenchHour, a.cfg.BenchMinute),
		"healthEvery":   shortDuration(a.cfg.HealthEvery),
		"passwordSet":   a.admin.Configured(),
		"running":       running,
		"lastError":     lastErr,
		"health":        h,
		"ranking":       r,
		"history":       hist,
		"nextHealth":    h.At.Add(a.cfg.HealthEvery),
		"nextBenchmark": a.NextBenchmark(last),
	}
	if hasProposal {
		out["proposal"] = p
	}
	if len(r.Scores) > 0 {
		out["desired"] = a.Desired(r, h)
	}
	if a.admin.Configured() {
		if c, err := a.admin.Combo(ctx, a.cfg.Combo); err == nil {
			out["combo"] = c.Models
		} else {
			out["comboError"] = err.Error()
		}
	}
	return out
}

func (a *Agent) record(ctx context.Context, c Change) {
	var hist []Change
	a.load(ctx, "history", &hist)
	hist = append([]Change{c}, hist...)
	if len(hist) > historyKeep {
		hist = hist[:historyKeep]
	}
	a.save(ctx, "history", hist)
}

func (a *Agent) load(ctx context.Context, key string, v any) bool {
	var rows []AgentState
	if err := a.db.WithContext(ctx).Where("key = ?", key).Limit(1).Find(&rows).Error; err != nil || len(rows) == 0 {
		return false
	}
	return json.Unmarshal([]byte(rows[0].Value), v) == nil
}

func (a *Agent) save(ctx context.Context, key string, v any) {
	b, err := json.Marshal(v)
	if err == nil {
		err = a.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).
			Create(&AgentState{Key: key, Value: string(b), UpdatedAt: time.Now()}).Error
	}
	if err != nil {
		logrus.WithError(err).WithField("key", key).Error("llmbench agent: save state")
	}
}

func (a *Agent) clear(ctx context.Context, key string) {
	if err := a.db.WithContext(ctx).Where("key = ?", key).Delete(&AgentState{}).Error; err != nil {
		logrus.WithError(err).WithField("key", key).Error("llmbench agent: clear state")
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}
