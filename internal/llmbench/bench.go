package llmbench

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// BenchFileVersion is the format version of files written by Collect and accepted by the import endpoint.
const BenchFileVersion = 1

// LocalProvider names the provider of locally collected answers; imported models are "local:<model>".
const LocalProvider = "local"

// BenchTask identifies a task a bench file was collected for, with the hash of the prompt it was asked.
type BenchTask struct {
	ID   string `json:"id"`
	Hash string `json:"hash"`
}

// BenchAnswer is one candidate answer collected outside the server; Err is set when the call failed.
type BenchAnswer struct {
	Model  string  `json:"model"`
	Task   string  `json:"task"`
	Rep    int     `json:"rep"`
	Answer string  `json:"answer,omitempty"`
	Secs   float64 `json:"secs"`
	Tokens int     `json:"tokens,omitempty"`
	Err    string  `json:"err,omitempty"`
}

// BenchFile holds answers collected by `bench run`, ready to be graded by the server.
type BenchFile struct {
	Version   int           `json:"version"`
	CreatedAt time.Time     `json:"createdAt"`
	Tasks     []BenchTask   `json:"tasks"`
	Answers   []BenchAnswer `json:"answers"`
}

// TaskHash fingerprints the prompt a task sends to models, so answers to an edited task can be told apart.
func TaskHash(t Task) string {
	sum := sha256.Sum256([]byte(t.FullPrompt()))
	return hex.EncodeToString(sum[:8])
}

// Collect asks every model each task repeats times, with the same prompt and token cap the server uses.
// Models are qualified IDs (e.g. "local:gpt-x"); progress, when set, is called after each answer.
func Collect(ctx context.Context, p *Providers, models []string, tasks []Task, repeats, workers int,
	progress func(BenchAnswer)) BenchFile {
	f := BenchFile{Version: BenchFileVersion, CreatedAt: time.Now().UTC()}
	for _, t := range tasks {
		f.Tasks = append(f.Tasks, BenchTask{ID: t.ID, Hash: TaskHash(t)})
	}
	type cell struct {
		model string
		task  Task
		rep   int
	}
	var cells []cell
	for _, m := range models {
		for _, t := range tasks {
			for rep := range max(repeats, 1) {
				cells = append(cells, cell{m, t, rep})
			}
		}
	}
	var mu sync.Mutex
	pool(ctx, len(cells), workers, func(i int) {
		c := cells[i]
		a := BenchAnswer{Model: c.model, Task: c.task.ID, Rep: c.rep}
		if ans, err := p.Chat(ctx, c.model, "", c.task.FullPrompt(), candidateTokens); err != nil {
			a.Err = err.Error()
		} else {
			a.Answer, a.Secs, a.Tokens = ans.Content, ans.Secs, ans.Tokens
		}
		mu.Lock()
		f.Answers = append(f.Answers, a)
		mu.Unlock()
		if progress != nil {
			progress(a)
		}
	})
	slices.SortFunc(f.Answers, func(a, b BenchAnswer) int {
		return cmp.Or(cmp.Compare(a.Model, b.Model), cmp.Compare(a.Task, b.Task), cmp.Compare(a.Rep, b.Rep))
	})
	return f
}

// RunImported grades answers collected by Collect through the same path as Run: hidden tests, then the judge
// against the reference answer. Answers to tasks the server does not know or whose prompt changed since the file
// was made, and answers from models outside the local provider, are dropped with a warning. Failed answers are
// kept as failed results without grading. With baseline, the configured judge's cached answers are graded too,
// as in Run. It returns the graded tasks, the results, and the warnings.
func (e *Engine) RunImported(ctx context.Context, g Grading, f BenchFile, baseline bool, workers int,
	emit func(string, any)) ([]Task, []QualityResult, []string) {
	var warnings []string
	known := map[string]Task{}
	for _, t := range e.RunTasks(nil, g) {
		known[t.ID] = t
	}
	allTasks := map[string]bool{}
	for _, t := range e.tasks {
		allTasks[t.ID] = true
	}
	var tasks []Task
	for _, bt := range f.Tasks {
		t, ok := known[bt.ID]
		switch {
		case ok && bt.Hash == TaskHash(t):
			tasks = append(tasks, t)
		case ok:
			warnings = append(warnings, fmt.Sprintf("task %s changed since the file was made; skipped", bt.ID))
		case allTasks[bt.ID]:
			warnings = append(warnings, fmt.Sprintf("task %s cannot be graded without a judge (%s); skipped", bt.ID, g.Reason))
		default:
			warnings = append(warnings, fmt.Sprintf("unknown task %s; skipped", bt.ID))
		}
	}
	var warnMu sync.Mutex
	ready, byTask := e.references(ctx, tasks, g, workers, func(ev string, data any) {
		if m, ok := data.(map[string]string); ev == "warn" && ok {
			warnMu.Lock()
			warnings = append(warnings, m["message"])
			warnMu.Unlock()
		}
		emit(ev, data)
	})
	readyByID := map[string]Task{}
	for _, t := range ready {
		readyByID[t.ID] = t
	}

	type cell struct {
		task   Task
		answer BenchAnswer
		judge  bool
	}
	listed := map[string]bool{}
	for _, bt := range f.Tasks {
		listed[bt.ID] = true
	}
	var cells []cell
	foreign := map[string]bool{}
	for _, a := range f.Answers {
		if !strings.HasPrefix(a.Model, LocalProvider+":") {
			if !foreign[a.Model] {
				foreign[a.Model] = true
				warnings = append(warnings, fmt.Sprintf("model %q is not a %s: model; its answers were skipped", a.Model, LocalProvider))
			}
			continue
		}
		if t, ok := readyByID[a.Task]; ok {
			cells = append(cells, cell{task: t, answer: a})
		} else if !listed[a.Task] {
			listed[a.Task] = true
			warnings = append(warnings, fmt.Sprintf("answers to task %s were skipped: the file does not list that task", a.Task))
		}
	}
	if judge := e.Judge(); baseline {
		for _, t := range ready {
			if ref := byTask[t.ID]; ref != nil && ref.Model == judge {
				cells = append(cells, cell{task: t, answer: BenchAnswer{Model: judge, Task: t.ID}, judge: true})
			}
		}
	}
	emit("phase", map[string]any{"phase": "evaluate", "total": len(cells)})

	var mu sync.Mutex
	results := make([]QualityResult, 0, len(cells))
	pool(ctx, len(cells), workers, func(i int) {
		c, ref := cells[i], byTask[cells[i].task.ID]
		var r QualityResult
		switch {
		case c.judge:
			r = e.gradeAnswer(ctx, g, c.answer.Model, c.task, ref, Answer{Content: ref.Content, Secs: ref.Secs, Tokens: ref.Tokens})
		case c.answer.Err != "":
			r = QualityResult{Model: c.answer.Model, Task: c.task.ID, Kind: c.task.Kind, Err: c.answer.Err}
		default:
			a := Answer{Content: c.answer.Answer, Secs: c.answer.Secs, Tokens: c.answer.Tokens}
			r = e.gradeAnswer(ctx, g, c.answer.Model, c.task, ref, a)
		}
		if ctx.Err() != nil {
			return
		}
		r.Rep = c.answer.Rep
		mu.Lock()
		results = append(results, r)
		mu.Unlock()
		emit("result", r)
	})
	return ready, results, warnings
}
