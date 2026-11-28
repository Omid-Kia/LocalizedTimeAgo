package llmbench

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

// Path is the benchmark page route; it has one segment, but static routes win over GET /:code in Echo.
const Path = "/bench"

const (
	// TokenHeader carries the access token on API requests; a token query parameter works too.
	TokenHeader   = "X-Bench-Token"
	maxImportBody = 32 << 20
	heartbeat     = 10 * time.Second
	maxModels     = 60
	maxWorkers    = 16
	maxRepeats    = 5
	testParallel  = 2
	modelsTimeout = 20 * time.Second
)

// importHeartbeat is how often a running import writes a space to keep proxies from closing the idle request.
var importHeartbeat = heartbeat

//go:embed web/index.html
var page []byte

// Handler serves the benchmark page and API.
type Handler struct {
	cfg       Config
	providers *Providers
	store     *Store
	engine    *Engine
	tasks     []Task
	runner    *Runner
	speedBusy atomic.Bool
	cancelMu  sync.Mutex
	cancels   map[string]context.CancelFunc
	agent     *Agent
	agentErr  string
}

// New validates the configuration and builds the handler.
func New(ctx context.Context, cfg Config, db *gorm.DB) (*Handler, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	tasks, err := LoadTasks()
	if err != nil {
		return nil, err
	}
	providers := NewProviders(cfg.Providers)
	store := NewStore(db)
	if err := store.MarkInterrupted(ctx); err != nil {
		logrus.WithError(err).Warn("llmbench: could not mark interrupted runs")
	}
	judge := store.Judge(ctx, cfg.Judge)
	runner := NewRunner(ctx, cfg.GoBin, cfg.WorkDir, testParallel)
	if cfg.AuthOff {
		logrus.Warn("llmbench: access token disabled (LLMBENCH_AUTH=off); anyone who can reach /bench can start runs")
	}
	h := &Handler{
		cfg: cfg, providers: providers, store: store, tasks: tasks, runner: runner, cancels: map[string]context.CancelFunc{},
		engine: NewEngine(providers, runner, store, judge, cfg.BackupJudges, tasks),
	}
	h.startAgent(ctx, db)
	return h, nil
}

func (h *Handler) startAgent(ctx context.Context, db *gorm.DB) {
	ac, err := AgentConfigFromEnv()
	if !ac.Enabled {
		return
	}
	if err != nil {
		h.agentErr = err.Error()
		logrus.WithError(err).Error("llmbench agent disabled: invalid configuration")
		return
	}
	var admin *RouterAdmin
	for _, p := range h.cfg.Providers {
		if p.Name == ac.Provider {
			admin = NewRouterAdmin(p.BaseURL, ac.Password)
		}
	}
	if admin == nil {
		h.agentErr = fmt.Sprintf("agent provider %q is not configured", ac.Provider)
		logrus.Error("llmbench agent disabled: " + h.agentErr)
		return
	}
	h.agent = NewAgent(ac, h.providers, h.engine, h.store, db, admin)
	h.agent.Start(ctx)
	names := make([]string, 0, len(ac.Combos))
	for _, c := range ac.Combos {
		names = append(names, c.Name+"("+c.RankBy+")")
	}
	logrus.WithFields(logrus.Fields{"combos": strings.Join(names, ","), "mode": ac.Mode, "provider": ac.Provider}).Info("llmbench agent started")
}

// Register mounts the page and the token-protected API on e.
func (h *Handler) Register(e *echo.Echo) {
	e.GET(Path, func(c echo.Context) error { return c.HTMLBlob(http.StatusOK, page) })
	g := e.Group(Path+"/api", h.auth)
	g.GET("/models", h.models)
	g.GET("/history", h.history(RunSpeed))
	g.GET("/history/:id", h.runData(RunSpeed))
	g.GET("/run", h.speedRun)
	g.POST("/run/cancel", h.cancelRun(RunSpeed))
	g.POST("/quality/cancel", h.cancelRun(RunQuality))
	g.POST("/agent/cancel", h.agentCancel)
	g.GET("/speed/latest", h.speedLatest)
	g.GET("/quality/tasks", h.qualityTasks)
	g.PUT("/judge", h.judgePut)
	g.GET("/quality/history", h.history(RunQuality))
	g.GET("/quality/history/:id", h.runData(RunQuality))
	g.GET("/quality/run", h.qualityRun)
	g.POST("/quality/import", h.qualityImport)
	g.GET("/scoring", h.scoringGet)
	g.PUT("/scoring", h.scoringPut)
	g.GET("/agent", h.agentStatus)
	g.POST("/agent/run/:job", h.agentRun)
	g.POST("/agent/apply", h.agentApply)
	g.POST("/agent/mode", h.agentMode)
	g.POST("/agent/custom", h.agentCustom)
	g.POST("/agent/cast", h.agentCast)
}

func (h *Handler) scoringGet(c echo.Context) error {
	return c.JSON(http.StatusOK, map[string]any{"config": h.store.Scoring(c.Request().Context()), "defaults": DefaultScoring()})
}

func (h *Handler) scoringPut(c echo.Context) error {
	var cfg ScoringConfig
	if err := c.Bind(&cfg); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid body"})
	}
	ctx := c.Request().Context()
	if err := h.store.SaveScoring(ctx, cfg); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
	out := map[string]any{"config": cfg}
	if h.agent != nil {
		if err := h.agent.Rescore(context.WithoutCancel(ctx)); err != nil {
			out["warning"] = "saved, but re-ranking the agent's benchmark failed: " + err.Error()
		}
	}
	return c.JSON(http.StatusOK, out)
}

func (h *Handler) agentStatus(c echo.Context) error {
	if h.agent == nil {
		return c.JSON(http.StatusOK, map[string]any{"enabled": false, "error": h.agentErr})
	}
	return c.JSON(http.StatusOK, h.agent.Status(c.Request().Context()))
}

func (h *Handler) agentRun(c echo.Context) error {
	if h.agent == nil {
		return c.JSON(http.StatusNotFound, map[string]string{"error": "agent is not enabled"})
	}
	if !h.agent.Trigger(c.Request().Context(), c.Param("job")) {
		return c.JSON(http.StatusConflict, map[string]string{"error": "unknown job or another agent job is running"})
	}
	return c.JSON(http.StatusAccepted, map[string]string{"started": c.Param("job")})
}

// runContext gives a run a context that survives the client disconnecting but can be cancelled from the page.
func (h *Handler) runContext(c echo.Context, kind string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(c.Request().Context()))
	h.cancelMu.Lock()
	h.cancels[kind] = cancel
	h.cancelMu.Unlock()
	return ctx, func() {
		h.cancelMu.Lock()
		delete(h.cancels, kind)
		h.cancelMu.Unlock()
		cancel()
	}
}

func (h *Handler) cancelRun(kind string) echo.HandlerFunc {
	return func(c echo.Context) error {
		h.cancelMu.Lock()
		cancel := h.cancels[kind]
		h.cancelMu.Unlock()
		if cancel == nil {
			return c.JSON(http.StatusNotFound, map[string]string{"error": "no " + kind + " run in progress"})
		}
		cancel()
		return c.JSON(http.StatusOK, map[string]string{"cancelled": kind})
	}
}

func (h *Handler) agentCancel(c echo.Context) error {
	if h.agent == nil || !h.agent.Cancel() {
		return c.JSON(http.StatusNotFound, map[string]string{"error": "no agent job running"})
	}
	return c.JSON(http.StatusOK, map[string]string{"cancelled": "agent"})
}

func (h *Handler) agentApply(c echo.Context) error {
	if h.agent == nil {
		return c.JSON(http.StatusNotFound, map[string]string{"error": "agent is not enabled"})
	}
	if err := h.agent.ApplyProposal(c.Request().Context(), c.QueryParam("combo")); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
	return c.JSON(http.StatusOK, map[string]string{"applied": "ok"})
}

func (h *Handler) agentCustom(c echo.Context) error {
	if h.agent == nil {
		return c.JSON(http.StatusNotFound, map[string]string{"error": "agent is not enabled"})
	}
	var body struct {
		Models []string `json:"models"`
	}
	if err := c.Bind(&body); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid body"})
	}
	if err := h.agent.SetCustom(c.Request().Context(), body.Models); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
	return c.JSON(http.StatusOK, map[string]any{"applied": body.Models})
}

func (h *Handler) agentCast(c echo.Context) error {
	if h.agent == nil {
		return c.JSON(http.StatusNotFound, map[string]string{"error": "agent is not enabled"})
	}
	var body struct {
		Combo  string   `json:"combo"`
		Models []string `json:"models"`
		Source string   `json:"source"`
	}
	if err := c.Bind(&body); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid body"})
	}
	source := truncate(body.Source, 80)
	if source == "" {
		source = "benchmark results"
	}
	if err := h.agent.Cast(c.Request().Context(), body.Combo, body.Models, source); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
	return c.JSON(http.StatusOK, map[string]any{"combo": body.Combo, "models": body.Models})
}

func (h *Handler) agentMode(c echo.Context) error {
	if h.agent == nil {
		return c.JSON(http.StatusNotFound, map[string]string{"error": "agent is not enabled"})
	}
	var body struct {
		Mode string `json:"mode"`
	}
	if err := c.Bind(&body); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid body"})
	}
	if err := h.agent.SetMode(c.Request().Context(), body.Mode); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
	return c.JSON(http.StatusOK, map[string]string{"mode": body.Mode})
}

func (h *Handler) auth(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		if h.cfg.AuthOff {
			return next(c)
		}
		tok := c.Request().Header.Get(TokenHeader)
		if tok == "" {
			tok = c.QueryParam("token")
		}
		if subtle.ConstantTimeCompare([]byte(tok), []byte(h.cfg.AccessToken)) != 1 {
			return c.JSON(http.StatusUnauthorized, map[string]string{"error": "invalid or missing access token"})
		}
		return next(c)
	}
}

func (h *Handler) models(c echo.Context) error {
	ctx, cancel := context.WithTimeout(c.Request().Context(), modelsTimeout)
	defer cancel()
	ids, warns := h.providers.ListModels(ctx)
	names := make([]string, 0, len(h.cfg.Providers))
	for _, p := range h.cfg.Providers {
		if !p.Hidden {
			names = append(names, p.Name)
		}
	}
	return c.JSON(http.StatusOK, map[string]any{
		"models": ids, "warnings": warns, "base": strings.Join(names, " + "), "prompt": DefaultSpeedPrompt,
	})
}

func (h *Handler) history(kind string) echo.HandlerFunc {
	return func(c echo.Context) error {
		out, err := h.store.History(c.Request().Context(), kind)
		if err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		return c.JSON(http.StatusOK, out)
	}
}

func (h *Handler) runData(kind string) echo.HandlerFunc {
	return func(c echo.Context) error {
		d, err := h.store.RunData(c.Request().Context(), kind, c.Param("id"))
		if err != nil {
			return c.JSON(http.StatusNotFound, map[string]string{"error": "not found"})
		}
		return c.JSONBlob(http.StatusOK, d)
	}
}

func (h *Handler) speedLatest(c echo.Context) error {
	out, err := h.store.LatestSpeed(c.Request().Context())
	if err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	return c.JSON(http.StatusOK, out)
}

func (h *Handler) qualityTasks(c echo.Context) error {
	ctx, cancel := context.WithTimeout(c.Request().Context(), modelsTimeout)
	defer cancel()
	ids, errs := h.providers.JudgeModels(ctx)
	warns := make([]string, 0, len(errs))
	for name, err := range errs {
		warns = append(warns, fmt.Sprintf("%s unreachable: %v", name, err))
	}
	sort.Strings(warns)
	return c.JSON(http.StatusOK, map[string]any{
		"judge": h.engine.Judge(), "race": h.runner.Race(), "tasks": h.tasks,
		"judgeModels": ids, "warnings": warns,
	})
}

// judgePut switches the judge model. The model is not checked against the provider's live list: a judge is
// often chosen because it is missing from that list right now (it is down, or the provider is unreachable),
// and a typo only costs a fallback to a backup judge on the next run. The provider must be configured.
func (h *Handler) judgePut(c echo.Context) error {
	var body struct {
		Judge string `json:"judge"`
	}
	if err := c.Bind(&body); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid body"})
	}
	judge := strings.TrimSpace(body.Judge)
	name, model, ok := strings.Cut(judge, ":")
	if !ok || model == "" {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "judge must be <provider>:<model>"})
	}
	client, ok := h.providers.Client(name)
	if !ok {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "unknown provider " + name})
	}
	warning := ""
	for _, p := range h.cfg.Providers {
		if p.Name == name && p.APIKey == "" {
			warning = "provider " + name + " has no API key, the judge will not answer"
		}
	}
	ctx, cancel := context.WithTimeout(c.Request().Context(), modelsTimeout)
	defer cancel()
	if infos, err := client.ListModelInfo(ctx); err == nil {
		found := false
		for _, m := range infos {
			if m.ID == model {
				found = true
				break
			}
		}
		if !found && warning == "" {
			warning = fmt.Sprintf("%s does not offer model %q right now", name, model)
		}
	}
	if err := h.store.SaveJudge(context.WithoutCancel(ctx), judge); err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
	h.engine.SetJudge(judge)
	return c.JSON(http.StatusOK, map[string]string{"judge": judge, "warning": warning})
}

func (h *Handler) speedRun(c echo.Context) error {
	if !h.speedBusy.CompareAndSwap(false, true) {
		return c.JSON(http.StatusConflict, map[string]string{"error": "a speed run is already in progress"})
	}
	defer h.speedBusy.Store(false)
	models := splitList(c.QueryParam("models"), maxModels)
	runs := intParam(c, "runs", 2, 1, 20)
	workers := intParam(c, "concurrency", 6, 1, maxWorkers)
	maxTokens := intParam(c, "max_tokens", 400, 16, 8000)
	prompt := c.QueryParam("prompt")
	if prompt == "" {
		prompt = DefaultSpeedPrompt
	}
	ctx, done := h.runContext(c, RunSpeed)
	defer done()
	sse := newSSE(c)
	defer sse.close()
	models, skipped, ok := h.preflight(ctx, sse, models)
	if !ok {
		return nil
	}
	if len(models) == 0 {
		sse.emit("done", map[string]any{"error": "none of the selected models are available right now", "skipped": skipped})
		return nil
	}
	settings := map[string]any{"at": time.Now().Format(time.DateTime), "runs": runs, "max_tokens": maxTokens, "prompt": prompt, "skipped": skipped}
	id, err := h.store.StartRun(ctx, RunSpeed, map[string]any{"count": 0, "runs": runs}, settings)
	if err != nil {
		sse.emit("done", map[string]any{"error": err.Error()})
		return nil
	}
	sse.emit("start", map[string]any{"total": len(models), "id": id, "skipped": skipped})
	var count atomic.Int32
	pool(ctx, len(models), workers, func(i int) {
		r := BenchSpeed(ctx, h.providers, models[i], runs, prompt, maxTokens)
		if ctx.Err() != nil {
			return
		}
		if err := h.store.AddResult(ctx, id, r); err != nil {
			logrus.WithError(err).Error("llmbench: save speed result")
		}
		count.Add(1)
		sse.emit("result", r)
	})
	status := finalStatus(ctx)
	if err := h.store.FinishRun(ctx, id, status, map[string]any{"count": count.Load(), "runs": runs}); err != nil {
		logrus.WithError(err).Error("llmbench: finish speed run")
	}
	sse.emit("done", map[string]any{"id": id, "cancelled": status == StatusCancelled})
	return nil
}

func (h *Handler) qualityRun(c echo.Context) error {
	if !h.engine.TryLock() {
		return c.JSON(http.StatusConflict, map[string]string{"error": "a quality run is already in progress"})
	}
	defer h.engine.Unlock()
	judge := h.engine.Judge()
	baseline := c.QueryParam("baseline") != "0"
	var models []string
	for _, m := range splitList(c.QueryParam("models"), maxModels) {
		if m == judge {
			baseline = true
		} else {
			models = append(models, m)
		}
	}
	taskIDs := splitList(c.QueryParam("tasks"), len(h.tasks))
	workers := intParam(c, "workers", 6, 1, maxWorkers)
	repeats := intParam(c, "repeats", 1, 1, maxRepeats)
	ctx, done := h.runContext(c, RunQuality)
	defer done()
	sse := newSSE(c)
	defer sse.close()
	models, skipped, ok := h.preflight(ctx, sse, models)
	if !ok {
		return nil
	}
	sse.emit("grading", map[string]any{"judge": judge})
	g := h.engine.ChooseGrading(ctx)
	if ctx.Err() != nil {
		sse.emit("done", map[string]any{"cancelled": true})
		return nil
	}
	if g.Mode == GradeBackup && contains(models, g.Judge) {
		models = slices.DeleteFunc(models, func(m string) bool { return m == g.Judge })
	}
	if len(models) == 0 && (len(skipped) > 0 || !baseline) {
		sse.emit("done", map[string]any{"error": "none of the selected models are available right now", "skipped": skipped})
		return nil
	}
	if baseline {
		models = append(models, judge)
	}
	tasks := h.engine.RunTasks(taskIDs, g)
	if len(tasks) == 0 {
		sse.emit("done", map[string]any{"error": "no model can judge right now (" + g.Reason + ") and none of the selected tasks has hidden tests", "skipped": skipped})
		return nil
	}
	settings := map[string]any{"at": time.Now().Format(time.DateTime), "judge": g.Judge, "grading": g, "race": h.runner.Race(),
		"repeats": repeats, "tasks": tasks, "skipped": skipped}
	summary := func(n int32) map[string]any {
		return map[string]any{"models": len(models), "tasks": len(tasks), "repeats": repeats, "answers": n}
	}
	id, err := h.store.StartRun(ctx, RunQuality, summary(0), settings)
	if err != nil {
		sse.emit("done", map[string]any{"error": err.Error()})
		return nil
	}
	sse.emit("start", map[string]any{"id": id, "skipped": skipped, "grading": g, "tasks": tasks})
	var count atomic.Int32
	h.engine.Run(ctx, g, models, taskIDs, workers, repeats, nil, func(ev string, data any) {
		if ev == "result" {
			if err := h.store.AddResult(ctx, id, data); err != nil {
				logrus.WithError(err).Error("llmbench: save quality result")
			}
			count.Add(1)
		}
		sse.emit(ev, data)
	})
	status := finalStatus(ctx)
	if err := h.store.FinishRun(ctx, id, status, summary(count.Load())); err != nil {
		logrus.WithError(err).Error("llmbench: finish quality run")
	}
	sse.emit("done", map[string]any{"id": id, "cancelled": status == StatusCancelled})
	return nil
}

// preflight pings the run's models and drops the ones that do not answer, so unavailable models are never
// benchmarked. It reports progress over SSE; when the run is cancelled meanwhile it ends the stream and
// returns ok=false.
func (h *Handler) preflight(ctx context.Context, sse *sse, models []string) ([]string, []HealthResult, bool) {
	sse.emit("check", map[string]any{"total": len(models)})
	n := 0
	ok, down := CheckModels(ctx, h.providers, models, func(r HealthResult) {
		n++
		sse.emit("checked", map[string]any{"done": n, "total": len(models), "model": r.Model, "ok": r.OK})
	})
	if ctx.Err() != nil {
		sse.emit("done", map[string]any{"cancelled": true})
		return nil, nil, false
	}
	return ok, down, true
}

func finalStatus(ctx context.Context) string {
	if ctx.Err() != nil {
		return StatusCancelled
	}
	return StatusDone
}

// sse writes server-sent events, keeping idle proxies alive with comment heartbeats.
// Writes after the client disconnects are dropped so the run still finishes and is saved.
type sse struct {
	mu   sync.Mutex
	w    *echo.Response
	dead bool
	stop chan struct{}
}

func newSSE(c echo.Context) *sse {
	w := c.Response()
	w.Header().Set(echo.HeaderContentType, "text/event-stream")
	w.Header().Set(echo.HeaderCacheControl, "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	w.Flush()
	s := &sse{w: w, stop: make(chan struct{})}
	go func() {
		t := time.NewTicker(heartbeat)
		defer t.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-t.C:
				s.write(": ping\n\n")
			}
		}
	}()
	return s
}

func (s *sse) emit(event string, data any) {
	b, err := json.Marshal(data)
	if err != nil {
		return
	}
	s.write(fmt.Sprintf("event: %s\ndata: %s\n\n", event, b))
}

func (s *sse) write(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dead {
		return
	}
	if _, err := s.w.Write([]byte(msg)); err != nil {
		s.dead = true
		return
	}
	s.w.Flush()
}

func (s *sse) close() { close(s.stop) }

func splitList(s string, limit int) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" && len(out) < limit {
			out = append(out, p)
		}
	}
	return out
}

func intParam(c echo.Context, name string, def, lo, hi int) int {
	v, err := strconv.Atoi(c.QueryParam(name))
	if err != nil {
		return def
	}
	return min(max(v, lo), hi)
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// qualityImport grades answers collected outside the server by `bench run` and stores them as a quality run.
// They go through the same grading as a normal run, so imported models compare directly with routed ones.
func (h *Handler) qualityImport(c echo.Context) error {
	c.Request().Body = http.MaxBytesReader(c.Response(), c.Request().Body, maxImportBody)
	var f BenchFile
	if err := json.NewDecoder(c.Request().Body).Decode(&f); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return c.JSON(http.StatusRequestEntityTooLarge, map[string]string{"error": "bench file is larger than 32 MiB"})
		}
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid bench file: " + err.Error()})
	}
	if f.Version != BenchFileVersion {
		return c.JSON(http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("unsupported bench file version %d (this server reads version %d)", f.Version, BenchFileVersion)})
	}
	if len(f.Answers) == 0 {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "bench file has no answers"})
	}
	if !h.engine.TryLock() {
		return c.JSON(http.StatusConflict, map[string]string{"error": "a quality run is already in progress"})
	}
	defer h.engine.Unlock()
	ctx, done := h.runContext(c, RunQuality)
	defer done()

	// Grading takes minutes and sends nothing meanwhile, which proxies treat as an idle request and close. From
	// here on the reply is 200 with spaces written every importHeartbeat ahead of the JSON (leading whitespace is
	// valid JSON); a failure after this point is reported in the body's "error" field.
	reply := startHeartbeat(c, importHeartbeat)
	g := h.engine.ChooseGrading(ctx)
	baseline := c.QueryParam("baseline") != "0"
	tasks, results, warnings := h.engine.RunImported(ctx, g, f, baseline, maxWorkers, func(string, any) {})
	if warnings == nil {
		warnings = []string{}
	}
	if len(results) == 0 {
		return reply(map[string]any{"error": "none of the answers could be graded", "warnings": warnings})
	}
	repeats := 1
	for _, a := range f.Answers {
		repeats = max(repeats, a.Rep+1)
	}
	models := map[string]bool{}
	for _, r := range results {
		models[r.Model] = true
	}
	settings := map[string]any{"at": time.Now().Format(time.DateTime), "judge": g.Judge, "grading": g, "race": h.runner.Race(),
		"repeats": repeats, "tasks": tasks, "source": "import", "createdAt": f.CreatedAt, "warnings": warnings}
	summary := map[string]any{"models": len(models), "tasks": len(tasks), "repeats": repeats, "answers": len(results), "source": "import"}
	store := context.WithoutCancel(ctx)
	id, err := h.store.StartRun(store, RunQuality, summary, settings)
	if err != nil {
		return reply(map[string]any{"error": err.Error(), "warnings": warnings})
	}
	for _, r := range results {
		if err := h.store.AddResult(store, id, r); err != nil {
			logrus.WithError(err).Error("llmbench: save imported result")
		}
	}
	status := finalStatus(ctx)
	if err := h.store.FinishRun(store, id, status, summary); err != nil {
		logrus.WithError(err).Error("llmbench: finish imported run")
	}
	return reply(map[string]any{"id": id, "grading": g, "answers": len(results), "status": status, "warnings": warnings})
}

// startHeartbeat commits a 200 JSON reply and writes a space every interval until the returned function writes
// the final body. Writes after the client is gone are ignored, so the caller still finishes and saves its work.
func startHeartbeat(c echo.Context, interval time.Duration) func(body any) error {
	w := c.Response()
	w.Header().Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	w.WriteHeader(http.StatusOK)
	var mu sync.Mutex
	write := func(b []byte) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = w.Write(b)
		w.Flush()
	}
	write([]byte(" "))
	stop := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				write([]byte(" "))
			case <-stop:
				return
			}
		}
	}()
	return func(body any) error {
		close(stop)
		<-stopped
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode import reply: %w", err)
		}
		write(b)
		return nil
	}
}
