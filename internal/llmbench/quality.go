package llmbench

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	maxScore         = 10.0
	candidateTokens  = 8000
	referenceTokens  = 12000
	judgeTokens      = 3000
	judgeOutputLimit = 1500
)

const judgeSystem = `You are a strict, impartial senior Go engineer grading one answer to a task.
You get the task, a grading checklist, a reference answer from a strong model (usually good but not guaranteed perfect), the candidate answer, and — for code tasks — results of hidden automated tests, which are ground truth for correctness.
Judge the candidate on its own merits: correctness first, then completeness against the checklist, then clarity and idiomatic Go. Do not reward length. An answer can beat the reference.
Scoring (0-10): 10 = fully correct and complete, as good as or better than the reference; 8-9 = correct with minor gaps; 5-7 = partly correct or missing important checklist items; 2-4 = mostly wrong; 0-1 = no real answer.
If hidden tests failed, the answer cannot be fully correct: cap the score at 6 unless the failure is clearly a harness issue.
Respond with JSON only, no prose and no code fences:
{"checklist":[{"item":"<checklist item>","met":"yes|partial|no"}],"reasoning":"<2-4 sentences>","score":<number 0-10>}`

// TestResult is the outcome of running hidden tests against an answer.
type TestResult struct {
	Passed int    `json:"passed"`
	Total  int    `json:"total"`
	Output string `json:"output"`
}

// CheckItem is one judged checklist line; Met is "yes", "partial" or "no".
type CheckItem struct {
	Item string `json:"item"`
	Met  any    `json:"met"`
}

// Verdict is the judge's grade for one answer.
type Verdict struct {
	Score     *float64    `json:"score"`
	Reasoning string      `json:"reasoning"`
	Checklist []CheckItem `json:"checklist"`
}

// QualityResult is one model's graded answer to one task.
type QualityResult struct {
	Model  string      `json:"model"`
	Task   string      `json:"task"`
	Rep    int         `json:"rep"`
	Kind   string      `json:"kind"`
	OK     bool        `json:"ok"`
	Err    string      `json:"err,omitempty"`
	Secs   float64     `json:"secs"`
	Answer string      `json:"answer,omitempty"`
	Tokens int         `json:"tokens,omitempty"`
	Tests  *TestResult `json:"tests,omitempty"`
	Judge  *Verdict    `json:"judge,omitempty"`
	Score  *float64    `json:"score"`
}

// Engine runs quality benchmarks: candidates answer tasks, hidden tests run, and the judge grades.
type Engine struct {
	busy      atomic.Bool
	providers *Providers
	runner    *Runner
	store     *Store
	mu        sync.RWMutex
	judge     string
	backups   []string
	tasks     []Task
}

// NewEngine wires the quality benchmark together.
func NewEngine(p *Providers, r *Runner, s *Store, judge string, backups []string, tasks []Task) *Engine {
	return &Engine{providers: p, runner: r, store: s, judge: judge, backups: backups, tasks: tasks}
}

// Judge returns the configured judge, whose answers are the reference and the baseline.
// It can change at runtime from the page.
func (e *Engine) Judge() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.judge
}

// SetJudge switches the judge; the reference cache is keyed by judge, so answers are rewritten on the next run.
func (e *Engine) SetJudge(judge string) {
	e.mu.Lock()
	e.judge = judge
	e.mu.Unlock()
}

// RunTasks returns the tasks a run can grade: all selected tasks, or only the machine-checked ones (hidden
// tests or mutation tests) when no model can judge.
func (e *Engine) RunTasks(ids []string, g Grading) []Task {
	tasks := e.SelectTasks(ids)
	if g.Mode != GradeTests {
		return tasks
	}
	var out []Task
	for _, t := range tasks {
		if t.Kind == KindCode || t.Kind == KindTestWrite {
			out = append(out, t)
		}
	}
	return out
}

// TryLock reserves the engine for one quality run at a time, manual or scheduled.
func (e *Engine) TryLock() bool { return e.busy.CompareAndSwap(false, true) }

// Unlock releases the engine.
func (e *Engine) Unlock() { e.busy.Store(false) }

// Run grades every model on every selected task repeats times and reports progress through emit; every
// result is passed to emit as soon as it is graded. Answers already graded in done are skipped, so a stopped run
// can be resumed. It returns the tasks that had a reference answer and the newly graded results.
// The configured judge answers each task once, because its answer is the cached reference; while it is
// unavailable its cached answers still serve as the baseline, and g.Judge grades instead.
func (e *Engine) Run(ctx context.Context, g Grading, models, taskIDs []string, workers, repeats int, done []QualityResult, emit func(string, any)) ([]Task, []QualityResult) {
	tasks := e.RunTasks(taskIDs, g)
	graded := map[string]bool{}
	for _, r := range done {
		if r.OK && r.Score != nil {
			graded[fmt.Sprintf("%s|%s|%d", r.Model, r.Task, r.Rep)] = true
		}
	}
	ready, byTask := e.references(ctx, tasks, g, workers, emit)
	type cell struct {
		model string
		task  Task
		rep   int
	}
	var cells []cell
	judge := e.Judge()
	for _, t := range ready {
		ref := byTask[t.ID]
		for _, m := range models {
			n := max(repeats, 1)
			if m == judge {
				if ref == nil || ref.Model != judge {
					continue
				}
				n = 1
			}
			for rep := 0; rep < n; rep++ {
				if !graded[fmt.Sprintf("%s|%s|%d", m, t.ID, rep)] {
					cells = append(cells, cell{m, t, rep})
				}
			}
		}
	}
	emit("phase", map[string]any{"phase": "evaluate", "total": len(cells)})

	var mu sync.Mutex
	results := make([]QualityResult, 0, len(cells))
	pool(ctx, len(cells), workers, func(i int) {
		r := e.evaluate(ctx, g, cells[i].model, cells[i].task, byTask[cells[i].task.ID])
		if ctx.Err() != nil {
			return
		}
		r.Rep = cells[i].rep
		mu.Lock()
		results = append(results, r)
		mu.Unlock()
		emit("result", r)
	})
	return ready, results
}

// SelectTasks returns the tasks with the given IDs, or all tasks when ids is empty.
func (e *Engine) SelectTasks(ids []string) []Task {
	if len(ids) == 0 {
		return e.tasks
	}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var out []Task
	for _, t := range e.tasks {
		if want[t.ID] {
			out = append(out, t)
		}
	}
	return out
}

// reference returns the configured judge's cached answer to a task. Without one, the judge writes it; a backup
// judge writes a reference that is used for this run only; a tests-only run goes without (nil, nil).
func (e *Engine) reference(ctx context.Context, t Task, g Grading) (*Reference, error) {
	judge := e.Judge()
	sum := sha256.Sum256([]byte(judge + t.FullPrompt()))
	hash := hex.EncodeToString(sum[:8])
	if ref, err := e.store.Reference(ctx, t.ID); err == nil && ref.Hash == hash {
		ref.Model = judge
		return ref, nil
	}
	if g.Mode == GradeTests {
		return nil, nil
	}
	a, err := e.providers.Chat(ctx, g.Judge, "", t.FullPrompt(), referenceTokens)
	if err != nil {
		return nil, err
	}
	ref := &Reference{TaskID: t.ID, Hash: hash, Content: a.Content, Secs: a.Secs, Tokens: a.Tokens, Model: g.Judge}
	if g.Judge != judge {
		return ref, nil
	}
	if err := e.store.SaveReference(ctx, ref); err != nil {
		return nil, err
	}
	return ref, nil
}

func (e *Engine) evaluate(ctx context.Context, g Grading, model string, t Task, ref *Reference) QualityResult {
	var a Answer
	if ref != nil && model == ref.Model {
		a = Answer{Content: ref.Content, Secs: ref.Secs, Tokens: ref.Tokens}
	} else {
		var err error
		if a, err = e.providers.Chat(ctx, model, "", t.FullPrompt(), candidateTokens); err != nil {
			return QualityResult{Model: model, Task: t.ID, Kind: t.Kind, Err: err.Error()}
		}
	}
	return e.gradeAnswer(ctx, g, model, t, ref, a)
}

// gradeAnswer runs the hidden tests on an answer and, when a judge and a reference are available, has it graded.
func (e *Engine) gradeAnswer(ctx context.Context, g Grading, model string, t Task, ref *Reference, a Answer) QualityResult {
	r := QualityResult{Model: model, Task: t.ID, Kind: t.Kind}
	r.OK, r.Answer, r.Secs, r.Tokens = true, a.Content, a.Secs, a.Tokens
	r.Tests = e.runTests(ctx, t, a.Content)
	if g.Judge != "" && ref != nil {
		r.Judge = e.grade(ctx, g.Judge, t, ref.Content, a.Content, r.Tests)
	}
	r.Score = combine(r.Tests, r.Judge)
	return r
}

func (e *Engine) runTests(ctx context.Context, t Task, answer string) *TestResult {
	code := extractGo(answer)
	switch t.Kind {
	case KindCode:
		hidden := t.Files["hidden_test.go"]
		names := testNames(hidden)
		res := &TestResult{Total: len(names)}
		if code == "" {
			res.Output = "no Go code block found in answer"
			return res
		}
		status, log, _ := e.runner.Test(ctx, map[string]string{"solution.go": code, "solution_test.go": hidden})
		for _, n := range names {
			if status[n] == "pass" {
				res.Passed++
			}
		}
		res.Output = log
		if res.Output == "" && res.Passed == res.Total {
			res.Output = "all tests passed"
		}
		return res
	case KindTestWrite:
		return e.runMutationTests(ctx, t, code)
	default:
		return nil
	}
}

func (e *Engine) runMutationTests(ctx context.Context, t Task, code string) *TestResult {
	var mutants []string
	for name := range t.Files {
		if strings.HasPrefix(name, "impl_mutant") {
			mutants = append(mutants, name)
		}
	}
	sort.Strings(mutants)
	res := &TestResult{Total: 1 + len(mutants)}
	if code == "" {
		res.Output = "no Go code block found in answer"
		return res
	}
	status, log, _ := e.runner.Test(ctx, map[string]string{"impl.go": t.Files["impl_correct.go"], "solution_test.go": code})
	if len(status) == 0 || hasFailure(status) {
		res.Output = "tests fail (or do not compile) against the CORRECT implementation:\n" + log
		return res
	}
	res.Passed = 1
	notes := []string{"passes on correct implementation"}
	for _, m := range mutants {
		st, _, _ := e.runner.Test(ctx, map[string]string{"impl.go": t.Files[m], "solution_test.go": code})
		label := strings.TrimSuffix(strings.TrimPrefix(m, "impl_"), ".go")
		if len(st) == 0 || hasFailure(st) {
			res.Passed++
			notes = append(notes, label+": caught")
		} else {
			notes = append(notes, label+": NOT caught")
		}
	}
	res.Output = strings.Join(notes, "\n")
	return res
}

var reJSONObject = regexp.MustCompile(`(?s)\{.*\}`)

func (e *Engine) grade(ctx context.Context, judge string, t Task, reference, answer string, tests *TestResult) *Verdict {
	parts := []string{
		"<task>\n" + t.FullPrompt() + "\n</task>",
		"<checklist>\n- " + strings.Join(t.Rubric, "\n- ") + "\n</checklist>",
		"<reference_answer>\n" + reference + "\n</reference_answer>",
		"<candidate_answer>\n" + answer + "\n</candidate_answer>",
	}
	if tests != nil {
		out := tests.Output
		if len(out) > judgeOutputLimit {
			out = out[:judgeOutputLimit]
		}
		parts = append(parts, fmt.Sprintf("<hidden_test_results>\npassed %d of %d\n%s\n</hidden_test_results>", tests.Passed, tests.Total, out))
	}
	last := ""
	for attempt := 0; attempt < 2; attempt++ {
		a, err := e.providers.Chat(ctx, judge, judgeSystem, strings.Join(parts, "\n\n"), judgeTokens)
		if err != nil {
			last = err.Error()
			continue
		}
		if v, ok := parseVerdict(a.Content); ok {
			return v
		}
		last = "judge returned unparseable output: " + truncate(a.Content, 200)
	}
	return &Verdict{Reasoning: last}
}

func parseVerdict(s string) (*Verdict, bool) {
	m := reJSONObject.FindString(s)
	if m == "" {
		return nil, false
	}
	var raw struct {
		Score     *float64    `json:"score"`
		Reasoning string      `json:"reasoning"`
		Checklist []CheckItem `json:"checklist"`
	}
	if json.Unmarshal([]byte(m), &raw) != nil || raw.Score == nil {
		return nil, false
	}
	sc := min(max(*raw.Score, 0), maxScore)
	return &Verdict{Score: &sc, Reasoning: raw.Reasoning, Checklist: raw.Checklist}, true
}

// combine blends hidden-test pass rate and the judge score with the default tests' share. Pages and rankings
// re-score answers with the saved formula (ScoringConfig.ResultScore); this stored value is the default view.
func combine(tests *TestResult, v *Verdict) *float64 {
	var js *float64
	if v != nil {
		js = v.Score
	}
	if tests == nil {
		return js
	}
	ts := maxScore * float64(tests.Passed) / float64(max(tests.Total, 1))
	if js == nil {
		return &ts
	}
	w := DefaultScoring().CodeTestWeight
	s := w*ts + (1-w)*(*js)
	return &s
}

var (
	reGoBlock  = regexp.MustCompile("(?s)```(?:go|golang)?[ \\t]*\\n(.*?)```")
	rePackage  = regexp.MustCompile(`(?m)^package\s+\w+`)
	reTestFunc = regexp.MustCompile(`(?m)^func (Test\w+)\(`)
)

// extractGo returns the largest Go code block of an answer, forced into package solution.
func extractGo(text string) string {
	code := ""
	for _, m := range reGoBlock.FindAllStringSubmatch(text, -1) {
		if len(m[1]) > len(code) {
			code = m[1]
		}
	}
	if code == "" && strings.HasPrefix(strings.TrimSpace(text), "package") {
		code = text
	}
	if code == "" {
		return ""
	}
	if loc := rePackage.FindStringIndex(code); loc != nil {
		return code[:loc[0]] + "package solution" + code[loc[1]:]
	}
	return "package solution\n\n" + code
}

func testNames(src string) []string {
	var names []string
	for _, m := range reTestFunc.FindAllStringSubmatch(src, -1) {
		names = append(names, m[1])
	}
	return names
}

func hasFailure(status map[string]string) bool {
	for _, s := range status {
		if s == "fail" {
			return true
		}
	}
	return false
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// pool runs fn(0..n-1) with at most workers in flight, stopping early when ctx is done.
func pool(ctx context.Context, n, workers int, fn func(int)) {
	sem := make(chan struct{}, max(workers, 1))
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			fn(i)
		}()
	}
	wg.Wait()
}

// references gets the reference answer of every task (see reference) and returns the tasks that can be graded:
// those with a reference, or every task whose reference did not fail on a tests-only run.
func (e *Engine) references(ctx context.Context, tasks []Task, g Grading, workers int, emit func(string, any)) ([]Task, map[string]*Reference) {
	emit("phase", map[string]any{"phase": "reference", "total": len(tasks)})
	refs := make([]*Reference, len(tasks))
	failed := make([]bool, len(tasks))
	pool(ctx, len(tasks), workers, func(i int) {
		ref, err := e.reference(ctx, tasks[i], g)
		if err != nil {
			failed[i] = true
			emit("warn", map[string]string{"message": fmt.Sprintf("reference for %s failed: %v", tasks[i].ID, err)})
			return
		}
		refs[i] = ref
	})
	var ready []Task
	byTask := map[string]*Reference{}
	for i, t := range tasks {
		if !failed[i] && (refs[i] != nil || g.Mode == GradeTests) {
			ready = append(ready, t)
			byTask[t.ID] = refs[i]
		}
	}
	return ready, byTask
}
