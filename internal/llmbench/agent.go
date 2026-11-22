package llmbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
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

// Combo ranking strategies.
const (
	RankOverall = "overall"
	RankQuality = "quality"
	RankSpeed   = "speed"
)

const (
	pingTimeout       = 90 * time.Second
	pingWorkers       = 8
	agentTick         = time.Minute
	historyKeep       = 50
	agentWorkers      = 6
	defaultTasks      = "02-lru,05-parallel-map,06-fix-search,08-retry,10-fix-race,12-write-tests,13-review-sql,14-goroutine-leak"
	defaultPinned     = "snapp/anthropic/claude-opus-5.5"
	defaultMinQuality = 85.0
	resumeWindow      = 24 * time.Hour
)

// ComboSpec describes one 9router combo the agent maintains and how its models are chosen.
type ComboSpec struct {
	Name   string `json:"name"`
	RankBy string `json:"rankBy"`
	// Pinned puts the agent's pinned model first while it is healthy.
	Pinned bool `json:"pinned"`
	// MinQuality is the lowest quality part (0–100) a model needs to enter a speed-ranked combo.
	MinQuality float64 `json:"minQuality,omitempty"`
	Size       int     `json:"size,omitempty"`
	// Match keeps only models whose ID contains it, e.g. "anthropic/" for an Anthropic-only combo.
	Match string `json:"match,omitempty"`
}

// AgentConfig controls the scheduled health checks, benchmarks and combo updates.
type AgentConfig struct {
	Enabled     bool          `json:"enabled"`
	Provider    string        `json:"provider"`
	Combos      []ComboSpec   `json:"combos"`
	Size        int           `json:"size"`
	Pinned      string        `json:"pinned"`
	Mode        string        `json:"mode"`
	HealthEvery time.Duration `json:"-"`
	// HealthWindow limits scheduled health checks to part of the week; nil means always.
	HealthWindow *WeeklyWindow `json:"-"`
	BenchDay     time.Weekday  `json:"-"`
	BenchHour    int           `json:"-"`
	BenchMinute  int           `json:"-"`
	Tasks        []string      `json:"tasks"`
	Password     string        `json:"-"`
	// Custom names a combo only the user edits, from the page; the agent never changes it. Empty disables it.
	Custom string `json:"custom"`
}

// AgentConfigFromEnv reads LLMBENCH_AGENT_* settings.
//
// LLMBENCH_AGENT_COMBOS is a JSON list of combo specs, e.g.
// [{"name":"snapp-combo","rankBy":"overall","pinned":true},{"name":"snapp-fast","rankBy":"speed","minQuality":85}].
// Without it one overall-ranked combo named by LLMBENCH_AGENT_COMBO is maintained.
func AgentConfigFromEnv() (AgentConfig, error) {
	c := AgentConfig{
		Enabled:  os.Getenv("LLMBENCH_AGENT_ENABLED") == "true",
		Provider: getenv("LLMBENCH_AGENT_PROVIDER", "9router"),
		Pinned:   getenv("LLMBENCH_AGENT_PINNED", defaultPinned),
		Mode:     getenv("LLMBENCH_AGENT_MODE", ModePropose),
		Tasks:    splitList(getenv("LLMBENCH_AGENT_TASKS", defaultTasks), 64),
		Password: os.Getenv("LLMBENCH_NINEROUTER_PASSWORD"),
		Custom:   getenv("LLMBENCH_AGENT_CUSTOM_COMBO", "my-combo"),
	}
	size, err := strconv.Atoi(getenv("LLMBENCH_AGENT_SIZE", "5"))
	if err != nil || size < 1 {
		return c, fmt.Errorf("LLMBENCH_AGENT_SIZE must be a positive number")
	}
	c.Size = size
	if raw := os.Getenv("LLMBENCH_AGENT_COMBOS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c.Combos); err != nil {
			return c, fmt.Errorf("LLMBENCH_AGENT_COMBOS is not valid JSON: %w", err)
		}
	} else {
		c.Combos = []ComboSpec{{Name: getenv("LLMBENCH_AGENT_COMBO", "snapp-combo"), RankBy: RankOverall, Pinned: true}}
	}
	seen := map[string]bool{}
	for i := range c.Combos {
		s := &c.Combos[i]
		if s.Name == "" || seen[s.Name] {
			return c, fmt.Errorf("combo names must be set and unique")
		}
		seen[s.Name] = true
		if s.RankBy != RankOverall && s.RankBy != RankQuality && s.RankBy != RankSpeed {
			return c, fmt.Errorf("combo %q: rankBy must be %q, %q or %q", s.Name, RankOverall, RankQuality, RankSpeed)
		}
		if s.Size <= 0 {
			s.Size = c.Size
		}
		if s.RankBy == RankSpeed && s.MinQuality <= 0 {
			s.MinQuality = defaultMinQuality
		}
	}
	if c.HealthWindow, err = parseWindow(getenv("LLMBENCH_AGENT_HEALTH_WINDOW", "sat 01:00-wed 20:00")); err != nil {
		return c, err
	}
	if c.HealthEvery, err = time.ParseDuration(getenv("LLMBENCH_AGENT_HEALTH_EVERY", "1h")); err != nil || c.HealthEvery < time.Minute {
		return c, fmt.Errorf("LLMBENCH_AGENT_HEALTH_EVERY must be a duration of at least 1m")
	}
	if c.BenchDay, c.BenchHour, c.BenchMinute, err = parseWeekly(getenv("LLMBENCH_AGENT_BENCHMARK", "sat 01:00")); err != nil {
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

// WeeklyWindow is a span of the week, possibly wrapping past Saturday, with both ends included.
type WeeklyWindow struct{ start, end int }

const minutesPerWeek = 7 * 24 * 60

// parseWindow parses "sat 01:00-wed 20:00"; "always" or "" means no window.
func parseWindow(s string) (*WeeklyWindow, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" || s == "always" {
		return nil, nil
	}
	from, to, ok := strings.Cut(s, "-")
	fd, fh, fm, err1 := parseWeekly(from)
	td, th, tm, err2 := parseWeekly(to)
	if !ok || err1 != nil || err2 != nil {
		return nil, fmt.Errorf("LLMBENCH_AGENT_HEALTH_WINDOW %q must look like \"sat 01:00-wed 20:00\" or \"always\"", s)
	}
	return &WeeklyWindow{start: int(fd)*1440 + fh*60 + fm, end: int(td)*1440 + th*60 + tm}, nil
}

// Contains reports whether t falls inside the window, in t's location.
func (w *WeeklyWindow) Contains(t time.Time) bool {
	if w == nil {
		return true
	}
	m := int(t.Weekday())*1440 + t.Hour()*60 + t.Minute()
	if w.start <= w.end {
		return m >= w.start && m <= w.end
	}
	return m >= w.start || m <= w.end
}

// slotStart returns the start of the health-check slot containing t, aligned to local midnight, so hourly
// checks land on the hour.
func slotStart(t time.Time, every time.Duration) time.Time {
	midnight := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
	return midnight.Add(t.Sub(midnight).Truncate(every))
}

// NextHealth returns when the next scheduled health check is due after the one at last, skipping time outside
// the health window.
func (a *Agent) NextHealth(now, last time.Time) time.Time {
	slot := slotStart(now, a.cfg.HealthEvery)
	if !last.Before(slot) {
		slot = slot.Add(a.cfg.HealthEvery)
	}
	for i := 0; i < minutesPerWeek; i++ {
		if a.cfg.HealthWindow.Contains(slot) {
			return slot
		}
		slot = slotStart(slot.Add(a.cfg.HealthEvery), a.cfg.HealthEvery)
	}
	return slot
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

// Ranking is the outcome of the latest benchmark, complete or not. Models graded on fewer tasks than the score
// formula's MinTasksRanked are left out.
type Ranking struct {
	At         time.Time    `json:"at"`
	RunID      string       `json:"runId"`
	Partial    bool         `json:"partial"`
	TotalTasks int          `json:"totalTasks"`
	Answers    int          `json:"answers"`
	Scores     []ModelScore `json:"scores"`
	Grading    Grading      `json:"grading"`
}

// benchRun remembers the agent's unfinished benchmark so it can be resumed.
type benchRun struct {
	RunID   string    `json:"runId"`
	Started time.Time `json:"started"`
	Tasks   []string  `json:"tasks"`
	Grader  string    `json:"grader"`
}

// Proposal is a combo change waiting for approval.
type Proposal struct {
	Combo  string    `json:"combo"`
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

// Progress describes the running agent job.
type Progress struct {
	Job     string    `json:"job"`
	Phase   string    `json:"phase"`
	Done    int       `json:"done"`
	Total   int       `json:"total"`
	Started time.Time `json:"started"`
	PhaseAt time.Time `json:"phaseAt"`
}

// AgentState is a key/value row holding the agent's persisted state as JSON.
type AgentState struct {
	Key       string `gorm:"primaryKey;size:64"`
	Value     string `gorm:"type:jsonb"`
	UpdatedAt time.Time
}

// TableName keeps benchmark tables apart from application tables.
func (AgentState) TableName() string { return "llmbench_agent_state" }

// Agent runs scheduled health checks and benchmarks and keeps 9router combos filled with the best models.
type Agent struct {
	cfg       AgentConfig
	providers *Providers
	engine    *Engine
	store     *Store
	db        *gorm.DB
	admin     *RouterAdmin
	mu        sync.Mutex
	progress  *Progress
	cancel    context.CancelFunc
	lastErr   string
}

// NewAgent wires the agent; admin may be nil when the provider is not a 9router.
func NewAgent(cfg AgentConfig, p *Providers, e *Engine, s *Store, db *gorm.DB, admin *RouterAdmin) *Agent {
	return &Agent{cfg: cfg, providers: p, engine: e, store: s, db: db, admin: admin}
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

// tick runs whatever is due. A benchmark starts with its own health check, so a health check due at the same
// time is not run separately.
func (a *Agent) tick(ctx context.Context) {
	now := time.Now()
	var last time.Time
	a.load(ctx, "lastBenchmark", &last)
	if last.IsZero() {
		last = now
		a.save(ctx, "lastBenchmark", last)
	}
	if !now.Before(a.NextBenchmark(last)) || a.interruptedBenchmark(ctx) {
		a.run(ctx, "benchmark", a.benchmark)
		return
	}
	var h HealthReport
	a.load(ctx, "health", &h)
	if !now.Before(a.NextHealth(now, h.At)) {
		a.run(ctx, "health", a.health)
	}
}

// interruptedBenchmark reports whether a recent benchmark was stopped by a restart rather than by the user.
func (a *Agent) interruptedBenchmark(ctx context.Context) bool {
	var b benchRun
	if !a.load(ctx, "benchRun", &b) || time.Since(b.Started) > resumeWindow {
		return false
	}
	st, err := a.store.RunStatus(ctx, b.RunID)
	return err == nil && st == StatusInterrupted
}

// resumable returns the unfinished benchmark to continue, if any, with its results so far.
func (a *Agent) resumable(ctx context.Context, g Grading) (string, []QualityResult) {
	var b benchRun
	if !a.load(ctx, "benchRun", &b) || time.Since(b.Started) > resumeWindow || !slices.Equal(b.Tasks, a.cfg.Tasks) || (b.Grader != g.Judge && (b.Grader != "" || g.Mode != GradeJudge)) {
		return "", nil
	}
	st, err := a.store.RunStatus(ctx, b.RunID)
	if err != nil || st == StatusDone {
		return "", nil
	}
	done, err := a.store.QualityResults(ctx, b.RunID)
	if err != nil || a.store.ReopenRun(ctx, b.RunID) != nil {
		return "", nil
	}
	return b.RunID, done
}

// NextBenchmark is the first scheduled benchmark after last.
func (a *Agent) NextBenchmark(last time.Time) time.Time {
	return nextWeekly(last, a.cfg.BenchDay, a.cfg.BenchHour, a.cfg.BenchMinute)
}

// Trigger starts a job in the background; it returns false when another agent job is running.
func (a *Agent) Trigger(ctx context.Context, job string) bool {
	fn := map[string]func(context.Context) error{"health": a.health, "benchmark": a.benchmark}[job]
	if fn == nil || a.busy() {
		return false
	}
	go a.run(context.WithoutCancel(ctx), job, fn)
	return true
}

// Cancel stops the running job; it returns false when nothing is running.
func (a *Agent) Cancel() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel == nil {
		return false
	}
	a.cancel()
	return true
}

func (a *Agent) busy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.progress != nil
}

func (a *Agent) run(ctx context.Context, job string, fn func(context.Context) error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.mu.Lock()
	if a.progress != nil {
		a.mu.Unlock()
		return
	}
	now := time.Now()
	a.progress = &Progress{Job: job, Started: now, PhaseAt: now}
	a.cancel = cancel
	a.mu.Unlock()
	err := fn(ctx)
	if err == nil && ctx.Err() != nil {
		err = errors.New("cancelled")
	}
	a.mu.Lock()
	took := time.Since(a.progress.Started).Round(time.Second).String()
	a.progress, a.cancel, a.lastErr = nil, nil, ""
	switch {
	case ctx.Err() != nil:
		a.lastErr = job + " cancelled"
	case err != nil:
		a.lastErr = fmt.Sprintf("%s failed: %v", job, err)
	}
	a.mu.Unlock()
	log := logrus.WithFields(logrus.Fields{"job": job, "took": took})
	if err != nil {
		log.WithError(err).Error("llmbench agent: job failed")
		return
	}
	log.Info("llmbench agent: job done")
}

func (a *Agent) setPhase(phase string, total int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.progress != nil {
		a.progress.Phase, a.progress.Total, a.progress.Done, a.progress.PhaseAt = phase, total, 0, time.Now()
	}
}

func (a *Agent) step() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.progress != nil {
		a.progress.Done++
	}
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
	a.setPhase("health", len(chat))
	results := make([]HealthResult, len(chat))
	pool(ctx, len(chat), pingWorkers, func(i int) {
		secs, err := c.Ping(ctx, chat[i], pingTimeout)
		results[i] = HealthResult{Model: chat[i], OK: err == nil, Secs: secs}
		if err != nil {
			results[i].Err = err.Error()
		}
		a.step()
	})
	if ctx.Err() != nil {
		return errors.New("cancelled")
	}
	a.save(ctx, "health", HealthReport{At: time.Now(), Results: results})
	// Combos are reconciled on a best-effort basis: a gateway hiccup must not stop the benchmark that follows.
	if err := a.reconcile(ctx, "health check"); err != nil {
		logrus.WithError(err).Warn("llmbench agent: reconcile after health check")
	}
	return nil
}

func (a *Agent) benchmark(ctx context.Context) error {
	if err := a.health(ctx); err != nil {
		// Models being down is a normal state and is recorded in the report instead of failing here. Only
		// infrastructure trouble reaches this point: carry on with the newest report and let the model list
		// below decide whether there is anything to benchmark.
		logrus.WithError(err).Warn("llmbench agent: health check before benchmark")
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
	a.setPhase("grading", 0)
	g := a.engine.ChooseGrading(ctx)
	if ctx.Err() != nil {
		return errors.New("cancelled")
	}
	models = slices.DeleteFunc(models, func(m string) bool { return m == g.Judge })
	models = append(models, a.engine.Judge())
	tasks := a.engine.RunTasks(a.cfg.Tasks, g)
	if len(tasks) == 0 {
		return fmt.Errorf("no model can judge (%s) and none of the agent's tasks has hidden tests", g.Reason)
	}
	summary := func(n int) map[string]any {
		return map[string]any{"models": len(models), "tasks": len(tasks), "repeats": 1, "agent": true, "answers": n}
	}

	runID, done := a.resumable(ctx, g)
	if runID == "" {
		now := time.Now()
		a.save(ctx, "lastBenchmark", now)
		settings := map[string]any{"at": now.Format(time.DateTime), "judge": g.Judge, "grading": g, "repeats": 1, "agent": true, "tasks": tasks}
		var err error
		if runID, err = a.store.StartRun(ctx, RunQuality, summary(0), settings); err != nil {
			return err
		}
		a.save(ctx, "benchRun", benchRun{RunID: runID, Started: now, Tasks: a.cfg.Tasks, Grader: g.Judge})
	}

	var kept []QualityResult
	for _, r := range done {
		if r.OK && r.Score != nil {
			kept = append(kept, r)
		}
	}
	_, fresh := a.engine.Run(ctx, g, models, a.cfg.Tasks, agentWorkers, 1, kept, func(ev string, data any) {
		switch ev {
		case "phase":
			if m, ok := data.(map[string]any); ok {
				phase, _ := m["phase"].(string)
				total, _ := m["total"].(int)
				a.setPhase(phase, total)
			}
		case "result":
			if err := a.store.AddResult(ctx, runID, data); err != nil {
				logrus.WithError(err).Error("llmbench agent: save result")
			}
			a.step()
		}
	})
	all := append(kept, fresh...)
	status := finalStatus(ctx)
	if err := a.store.FinishRun(ctx, runID, status, summary(len(all))); err != nil {
		logrus.WithError(err).Error("llmbench agent: finish run")
	}
	if status == StatusDone {
		a.clear(ctx, "benchRun")
	}

	cfg := a.store.Scoring(ctx)
	need := min(cfg.MinTasksRanked, len(tasks))
	scores := a.rank(all, need, cfg)
	if len(scores) == 0 {
		if status != StatusDone {
			return fmt.Errorf("stopped before any model was graded on %d tasks; resume to continue", need)
		}
		return errors.New("no model could be ranked")
	}
	keep := context.WithoutCancel(ctx)
	a.save(keep, "ranking", Ranking{At: time.Now(), RunID: runID, Partial: status != StatusDone, TotalTasks: len(tasks), Answers: len(all), Scores: scores, Grading: g})
	reason := "weekly benchmark"
	if g.Mode != GradeJudge {
		reason += " (" + gradingLabel(g) + ")"
	}
	if status != StatusDone {
		reason = fmt.Sprintf("partial benchmark (%d answers)", len(all))
	}
	if err := a.reconcile(keep, reason); err != nil {
		return err
	}
	if status != StatusDone {
		return fmt.Errorf("stopped after %d answers; ranking updated from them, run it again to resume", len(all))
	}
	return nil
}

func (a *Agent) rank(results []QualityResult, need int, cfg ScoringConfig) []ModelScore {
	judge := a.engine.Judge()
	var scores []ModelScore
	for _, sc := range ScoreModels(results, judge, cfg) {
		if sc.Model != judge && sc.Tasks >= need {
			scores = append(scores, sc)
		}
	}
	return scores
}

// Rescore re-ranks the latest benchmark with the saved score formula and updates the combos to match.
func (a *Agent) Rescore(ctx context.Context) error {
	var r Ranking
	if !a.load(ctx, "ranking", &r) || r.RunID == "" {
		return nil
	}
	results, err := a.store.QualityResults(ctx, r.RunID)
	if err != nil {
		return err
	}
	cfg := a.store.Scoring(ctx)
	need := cfg.MinTasksRanked
	if r.TotalTasks > 0 {
		need = min(need, r.TotalTasks)
	}
	if scores := a.rank(results, need, cfg); len(scores) > 0 {
		r.Scores = scores
		a.save(ctx, "ranking", r)
	}
	return a.reconcile(ctx, "score formula changed")
}

// Rank orders ranked models for a combo spec. Speed-ranked combos only admit models whose quality part reaches
// MinQuality; ties fall back to the overall score.
func Rank(scores []ModelScore, spec ComboSpec) []ModelScore {
	out := make([]ModelScore, 0, len(scores))
	for _, s := range scores {
		if spec.Match != "" && !strings.Contains(s.Model, spec.Match) {
			continue
		}
		if spec.RankBy == RankSpeed && (s.Parts.Speed == nil || s.Parts.Quality < spec.MinQuality) {
			continue
		}
		out = append(out, s)
	}
	key := func(s ModelScore) float64 {
		switch spec.RankBy {
		case RankQuality:
			return s.Parts.Quality
		case RankSpeed:
			return *s.Parts.Speed
		default:
			return float64(s.Overall)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		ki, kj := key(out[i]), key(out[j])
		if ki != kj {
			return ki > kj
		}
		if out[i].Parts.Reliability != out[j].Parts.Reliability {
			return out[i].Parts.Reliability > out[j].Parts.Reliability
		}
		return out[i].Overall > out[j].Overall
	})
	return out
}

// Lineup is the combo the latest ranking calls for, ignoring current health: the pinned model first when the
// spec pins it, then the spec's best ranked models.
func (a *Agent) Lineup(spec ComboSpec, r Ranking) []string {
	var out []string
	if spec.Pinned && a.cfg.Pinned != "" && strings.Contains(a.cfg.Pinned, spec.Match) {
		out = append(out, a.cfg.Pinned)
	}
	ranked := 0
	for _, s := range Rank(r.Scores, spec) {
		if ranked >= spec.Size {
			break
		}
		m := strings.TrimPrefix(s.Model, a.cfg.Provider+":")
		if m != a.cfg.Pinned && !slices.Contains(out, m) {
			out = append(out, m)
			ranked++
		}
	}
	return out
}

// HealthAdjust is what should run in 9router right now: the lineup with every unhealthy member replaced, in its
// position, by the next best healthy model for the spec. An unhealthy pinned model is left out without a stand-in.
// Members return as soon as a health check sees them healthy again. Models the health check did not cover are kept.
func (a *Agent) HealthAdjust(spec ComboSpec, lineup []string, r Ranking, h HealthReport) []string {
	status := map[string]bool{}
	for _, x := range h.Results {
		status[x.Model] = x.OK
	}
	healthy := func(m string) bool { ok, checked := status[m]; return ok || !checked }
	var standIns []string
	for _, s := range Rank(r.Scores, spec) {
		m := strings.TrimPrefix(s.Model, a.cfg.Provider+":")
		if m != a.cfg.Pinned && healthy(m) && !slices.Contains(lineup, m) {
			standIns = append(standIns, m)
		}
	}
	out := make([]string, 0, len(lineup))
	for _, m := range lineup {
		switch {
		case healthy(m):
			out = append(out, m)
		case m != a.cfg.Pinned && len(standIns) > 0:
			out = append(out, standIns[0])
			standIns = standIns[1:]
		}
	}
	return out
}

// Desired is what the agent would run for a spec given a ranking and health: the ranking's lineup, health-adjusted.
func (a *Agent) Desired(spec ComboSpec, r Ranking, h HealthReport) []string {
	return a.HealthAdjust(spec, a.Lineup(spec, r), r, h)
}

func (a *Agent) reconcile(ctx context.Context, reason string) error {
	var r Ranking
	var h HealthReport
	a.load(ctx, "ranking", &r)
	a.load(ctx, "health", &h)
	if !a.admin.Configured() {
		return nil
	}
	var errs []error
	list, err := a.admin.Combos(ctx)
	if err != nil {
		return err
	}
	used := map[string]bool{}
	for _, spec := range a.cfg.Combos {
		if err := a.reconcileCombo(ctx, spec, list, used, r, h, reason); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", spec.Name, err))
		}
	}
	return errors.Join(errs...)
}

// comboRef remembers which 9router combo a managed combo (an agent spec or the custom one) maps to. A rename in
// the dashboard keeps the combo's id, so the agent still finds it after the user renames it.
type comboRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// matchCombo picks the 9router combo that backs a managed combo out of the list. The exact name wins, then the
// combo remembered by id (a rename keeps the id), then the combo that still holds the lineup we wrote.
func matchCombo(list []Combo, name, savedID string, lineup []string, used map[string]bool) *Combo {
	for i := range list {
		if list[i].Name == name && !used[list[i].ID] {
			return &list[i]
		}
	}
	if savedID != "" && !used[savedID] {
		for i := range list {
			if list[i].ID == savedID {
				return &list[i]
			}
		}
	}
	best, bestScore := -1, 0
	for i := range list {
		if used[list[i].ID] {
			continue
		}
		if n := overlap(lineup, list[i].Models); n > bestScore {
			best, bestScore = i, n
		}
	}
	if best < 0 {
		return nil
	}
	return &list[best]
}

// overlap counts the models two lists share.
func overlap(x, y []string) int {
	n := 0
	for _, m := range x {
		if slices.Contains(y, m) {
			n++
		}
	}
	return n
}

// resolveCombo returns the 9router combo a managed combo name maps to, remembering it so a rename is found the
// next time. It reports an error when the combos cannot be listed.
func (a *Agent) resolveCombo(ctx context.Context, list []Combo, name string, used map[string]bool) (*Combo, error) {
	var ref comboRef
	a.load(ctx, "combo:"+name, &ref)
	var lineup []string
	a.load(ctx, "lineup:"+name, &lineup)
	c := matchCombo(list, name, ref.ID, lineup, used)
	if c == nil {
		return nil, nil
	}
	used[c.ID] = true
	if ref.ID != c.ID || ref.Name != c.Name {
		a.save(ctx, "combo:"+name, comboRef{ID: c.ID, Name: c.Name})
		if ref.Name != "" && ref.Name != c.Name {
			a.record(ctx, Change{Proposal: Proposal{Combo: name, At: time.Now(),
				Reason: "combo renamed in 9router: " + ref.Name + " → " + c.Name}, By: "user"})
		}
	}
	return c, nil
}

// target is the 9router combo a managed combo name maps to right now, or nil when there is none.
func (a *Agent) target(ctx context.Context, name string) (*Combo, error) {
	if !a.admin.Configured() {
		return nil, nil
	}
	list, err := a.admin.Combos(ctx)
	if err != nil {
		return nil, err
	}
	return a.resolveCombo(ctx, list, name, map[string]bool{})
}

// reconcileCombo keeps one agent combo in shape. A ranking that calls for a different lineup is proposed, or
// adopted in auto mode. Health changes are applied straight away in every mode: down members are swapped for
// stand-ins and swapped back once they recover.
func (a *Agent) reconcileCombo(ctx context.Context, spec ComboSpec, list []Combo, used map[string]bool, r Ranking, h HealthReport, reason string) error {
	var lineup []string
	if !a.load(ctx, "lineup:"+spec.Name, &lineup) {
		lineup = nil
	}
	current, err := a.resolveCombo(ctx, list, spec.Name, used)
	if err != nil {
		return err
	}
	if current == nil {
		current = &Combo{Name: spec.Name}
	}
	if lineup == nil {
		lineup = current.Models
		a.save(ctx, "lineup:"+spec.Name, lineup)
	}
	why := "health check"
	if len(r.Scores) > 0 {
		if want := a.Lineup(spec, r); len(want) > 0 && !slices.Equal(want, lineup) {
			p := Proposal{Combo: spec.Name, At: time.Now(), Reason: reason, From: lineup, To: want}
			if a.Mode(ctx) == ModeAuto {
				lineup, why = want, reason
				a.save(ctx, "lineup:"+spec.Name, lineup)
				a.clear(ctx, "proposal:"+spec.Name)
			} else {
				var prev Proposal
				if !a.load(ctx, "proposal:"+spec.Name, &prev) || !slices.Equal(prev.To, want) {
					a.save(ctx, "proposal:"+spec.Name, p)
					a.record(ctx, Change{Proposal: p, By: "agent"})
				}
			}
		} else {
			a.clear(ctx, "proposal:"+spec.Name)
		}
	}
	if len(lineup) == 0 {
		return nil
	}
	effective := a.HealthAdjust(spec, lineup, r, h)
	if len(effective) == 0 {
		// Every member is down: keep the combo as it is and retry on the next health check. This is an outage,
		// not a failure of the job running the check.
		a.record(ctx, Change{Proposal: Proposal{Combo: spec.Name, At: time.Now(), Reason: "health: no healthy model, left unchanged",
			From: current.Models}, By: "agent"})
		return nil
	}
	if slices.Equal(effective, current.Models) {
		return nil
	}
	if why == "health check" {
		why = describeSwap(lineup, effective)
	}
	return a.write(ctx, Proposal{Combo: spec.Name, At: time.Now(), Reason: why, From: current.Models, To: effective}, "agent")
}

// describeSwap explains a health-driven change in a history entry.
func describeSwap(lineup, effective []string) string {
	var down, in []string
	for _, m := range lineup {
		if !slices.Contains(effective, m) {
			down = append(down, m)
		}
	}
	for _, m := range effective {
		if !slices.Contains(lineup, m) {
			in = append(in, m)
		}
	}
	switch {
	case len(down) == 0:
		return "health: all lineup members back"
	case len(in) == 0:
		return "health: " + strings.Join(down, ", ") + " down"
	default:
		return "health: " + strings.Join(down, ", ") + " down; standing in: " + strings.Join(in, ", ")
	}
}

// maxCustomModels caps the custom combo; 9router tries the models in order, so a longer list adds nothing.
const maxCustomModels = 20

// SetCustom replaces the models of the user's custom combo after checking that the provider offers each one.
func (a *Agent) SetCustom(ctx context.Context, models []string) error {
	if a.cfg.Custom == "" {
		return errors.New("custom combo is disabled (LLMBENCH_AGENT_CUSTOM_COMBO)")
	}
	if err := a.validateModels(ctx, models); err != nil {
		return err
	}
	a.save(ctx, "lineup:"+a.cfg.Custom, models)
	return a.write(ctx, Proposal{Combo: a.cfg.Custom, At: time.Now(), Reason: "custom combo edited", To: models}, "user")
}

// Cast sets a combo straight from benchmark results the user picked. For an agent combo the models become its
// lineup, so health swaps keep protecting it; the custom combo is written as is.
func (a *Agent) Cast(ctx context.Context, combo string, models []string, source string) error {
	reason := "set from " + source
	if combo != "" && combo == a.cfg.Custom {
		if err := a.validateModels(ctx, models); err != nil {
			return err
		}
		a.save(ctx, "lineup:"+combo, models)
		return a.write(ctx, Proposal{Combo: combo, At: time.Now(), Reason: reason, To: models}, "user")
	}
	var spec *ComboSpec
	for i := range a.cfg.Combos {
		if a.cfg.Combos[i].Name == combo {
			spec = &a.cfg.Combos[i]
		}
	}
	if spec == nil {
		return fmt.Errorf("unknown combo %q", combo)
	}
	if err := a.validateModels(ctx, models); err != nil {
		return err
	}
	var r Ranking
	var h HealthReport
	a.load(ctx, "ranking", &r)
	a.load(ctx, "health", &h)
	a.save(ctx, "lineup:"+combo, models)
	a.clear(ctx, "proposal:"+combo)
	return a.write(ctx, Proposal{Combo: combo, At: time.Now(), Reason: reason, To: a.HealthAdjust(*spec, models, r, h)}, "user")
}

// validateModels checks a user-picked model list against what the agent provider offers.
func (a *Agent) validateModels(ctx context.Context, models []string) error {
	if len(models) == 0 || len(models) > maxCustomModels {
		return fmt.Errorf("pick between 1 and %d models", maxCustomModels)
	}
	c, ok := a.providers.Client(a.cfg.Provider)
	if !ok {
		return fmt.Errorf("agent provider %q is not configured", a.cfg.Provider)
	}
	infos, err := c.ListModelInfo(ctx)
	if err != nil {
		return fmt.Errorf("list models: %w", err)
	}
	known := map[string]bool{}
	for _, m := range infos {
		known[m.ID] = true
	}
	seen := map[string]bool{}
	for _, m := range models {
		if !known[m] {
			return fmt.Errorf("%s does not offer model %q", a.cfg.Provider, m)
		}
		if seen[m] {
			return fmt.Errorf("model %q is listed twice", m)
		}
		seen[m] = true
	}
	return nil
}

// ApplyProposal adopts the pending proposal as the combo's lineup and writes it to 9router, health-adjusted.
func (a *Agent) ApplyProposal(ctx context.Context, combo string) error {
	var p Proposal
	if !a.load(ctx, "proposal:"+combo, &p) || len(p.To) == 0 {
		return fmt.Errorf("no pending proposal for %q", combo)
	}
	var r Ranking
	var h HealthReport
	a.load(ctx, "ranking", &r)
	a.load(ctx, "health", &h)
	effective := p.To
	for _, spec := range a.cfg.Combos {
		if spec.Name == combo {
			effective = a.HealthAdjust(spec, p.To, r, h)
		}
	}
	a.save(ctx, "lineup:"+combo, p.To)
	a.clear(ctx, "proposal:"+combo)
	p.To = effective
	return a.write(ctx, p, "user")
}

// write sets a combo's models in 9router, creating the combo if needed, and records the change.
func (a *Agent) write(ctx context.Context, p Proposal, by string) error {
	target, err := a.target(ctx, p.Combo)
	if err != nil {
		target = nil
	}
	if target != nil {
		p.From = target.Models
		err = a.admin.SetModels(ctx, target.ID, p.To)
	} else {
		var combo *Combo
		combo, err = a.admin.EnsureCombo(ctx, p.Combo)
		if err == nil {
			p.From = combo.Models
			err = a.admin.SetModels(ctx, combo.ID, p.To)
		}
	}
	ch := Change{Proposal: p, Applied: err == nil, By: by}
	if err != nil {
		ch.Err = err.Error()
	}
	a.record(ctx, ch)
	return err
}

// comboModels is a combo's models, or nil when there is no combo.
func comboModels(c *Combo) []string {
	if c == nil {
		return nil
	}
	return c.Models
}

// liveName is the name a combo has in 9router, or the configured name when there is none.
func liveName(name string, c *Combo) string {
	if c != nil && c.Name != "" {
		return c.Name
	}
	return name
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
	var hist []Change
	var last time.Time
	a.load(ctx, "health", &h)
	a.load(ctx, "ranking", &r)
	a.load(ctx, "history", &hist)
	a.load(ctx, "lastBenchmark", &last)
	a.mu.Lock()
	var progress *Progress
	if a.progress != nil {
		p := *a.progress
		progress = &p
	}
	lastErr := a.lastErr
	a.mu.Unlock()

	var list []Combo
	var comboErr string
	if a.admin.Configured() {
		if l, err := a.admin.Combos(ctx); err == nil {
			list = l
		} else {
			comboErr = err.Error()
		}
	}
	used := map[string]bool{}
	combos := make([]map[string]any, 0, len(a.cfg.Combos))
	for _, spec := range a.cfg.Combos {
		c := map[string]any{"spec": spec}
		if len(list) > 0 {
			if t, err := a.resolveCombo(ctx, list, spec.Name, used); err == nil && t != nil {
				c["current"] = t.Models
				if t.Name != spec.Name {
					c["liveName"] = t.Name
				}
			} else {
				c["missing"] = true
			}
		} else if comboErr == "" {
			c["missing"] = true
		}
		if len(r.Scores) > 0 {
			c["desired"] = a.Desired(spec, r, h)
		}
		var p Proposal
		if a.load(ctx, "proposal:"+spec.Name, &p) {
			c["proposal"] = p
		}
		var lineup []string
		if a.load(ctx, "lineup:"+spec.Name, &lineup) {
			c["lineup"] = lineup
		}
		combos = append(combos, c)
	}
	running := ""
	if progress != nil {
		running = progress.Job
	}
	var br benchRun
	resumable := ""
	if a.load(ctx, "benchRun", &br) && time.Since(br.Started) <= resumeWindow {
		if st, err := a.store.RunStatus(ctx, br.RunID); err == nil && st != StatusDone && st != StatusRunning {
			resumable = br.RunID
		}
	}
	var custom *Combo
	if len(list) > 0 && a.cfg.Custom != "" {
		custom, _ = a.resolveCombo(ctx, list, a.cfg.Custom, used)
	}
	return map[string]any{
		"enabled": true, "config": a.cfg, "mode": a.Mode(ctx), "judge": a.engine.Judge(),
		"schedule":      fmt.Sprintf("every %s at %02d:%02d", a.cfg.BenchDay, a.cfg.BenchHour, a.cfg.BenchMinute),
		"healthEvery":   shortDuration(a.cfg.HealthEvery),
		"passwordSet":   a.admin.Configured(),
		"running":       running,
		"progress":      progress,
		"lastError":     lastErr,
		"resumable":     resumable,
		"custom":        map[string]any{"name": a.cfg.Custom, "current": comboModels(custom), "liveName": liveName(a.cfg.Custom, custom), "exists": custom != nil},
		"comboError":    comboErr,
		"health":        h,
		"ranking":       r,
		"combos":        combos,
		"history":       hist,
		"nextHealth":    a.NextHealth(time.Now(), h.At),
		"healthWindow":  os.Getenv("LLMBENCH_AGENT_HEALTH_WINDOW"),
		"nextBenchmark": a.NextBenchmark(last),
	}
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
	err := a.db.WithContext(context.WithoutCancel(ctx)).Where("key = ?", key).Limit(1).Find(&rows).Error
	if err != nil || len(rows) == 0 {
		return false
	}
	return json.Unmarshal([]byte(rows[0].Value), v) == nil
}

func (a *Agent) save(ctx context.Context, key string, v any) {
	b, err := json.Marshal(v)
	if err == nil {
		err = a.db.WithContext(context.WithoutCancel(ctx)).Clauses(clause.OnConflict{UpdateAll: true}).
			Create(&AgentState{Key: key, Value: string(b), UpdatedAt: time.Now()}).Error
	}
	if err != nil {
		logrus.WithError(err).WithField("key", key).Error("llmbench agent: save state")
	}
}

func (a *Agent) clear(ctx context.Context, key string) {
	if err := a.db.WithContext(context.WithoutCancel(ctx)).Where("key = ?", key).Delete(&AgentState{}).Error; err != nil {
		logrus.WithError(err).WithField("key", key).Error("llmbench agent: clear state")
	}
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
