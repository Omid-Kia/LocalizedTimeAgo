package llmbench

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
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
