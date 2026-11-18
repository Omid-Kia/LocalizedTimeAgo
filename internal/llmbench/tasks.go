package llmbench

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
)

// Task files are stored as *.go.txt so the Go tool, vet and linters never treat them as part of this module.
//
//go:embed tasks
var tasksFS embed.FS

// Task kinds.
const (
	KindCode      = "code"
	KindTestWrite = "testwrite"
	KindJudge     = "judge"
)

const (
	codeSuffix = "\n\nAnswer with exactly one ```go code block containing a complete file in `package solution` " +
		"(imports included, no main function, no tests). Keep any explanation short and after the code block."
	testSuffix = "\n\nKeep any explanation short and after the code block."
)

// Task is one benchmark prompt with its grading checklist and hidden files.
type Task struct {
	ID     string            `json:"id"`
	Title  string            `json:"title"`
	Kind   string            `json:"kind"`
	Prompt string            `json:"prompt"`
	Rubric []string          `json:"rubric"`
	Files  map[string]string `json:"-"`
}

// FullPrompt is the prompt as sent to models, including the answer-format instruction.
func (t Task) FullPrompt() string {
	switch t.Kind {
	case KindCode:
		return t.Prompt + codeSuffix
	case KindTestWrite:
		return t.Prompt + testSuffix
	default:
		return t.Prompt
	}
}

// LoadTasks reads the embedded task set, sorted by ID.
func LoadTasks() ([]Task, error) {
	dirs, err := fs.ReadDir(tasksFS, "tasks")
	if err != nil {
		return nil, fmt.Errorf("read tasks: %w", err)
	}
	var tasks []Task
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		t, err := loadTask(path.Join("tasks", d.Name()))
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].ID < tasks[j].ID })
	return tasks, nil
}

func loadTask(dir string) (Task, error) {
	var t Task
	b, err := tasksFS.ReadFile(path.Join(dir, "task.json"))
	if err != nil {
		return t, fmt.Errorf("read %s: %w", dir, err)
	}
	if err := json.Unmarshal(b, &t); err != nil {
		return t, fmt.Errorf("parse %s: %w", dir, err)
	}
	t.Files = map[string]string{}
	entries, err := fs.ReadDir(tasksFS, dir)
	if err != nil {
		return t, fmt.Errorf("list %s: %w", dir, err)
	}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".txt")
		if !ok {
			continue
		}
		body, err := tasksFS.ReadFile(path.Join(dir, e.Name()))
		if err != nil {
			return t, fmt.Errorf("read %s/%s: %w", dir, e.Name(), err)
		}
		t.Files[name] = string(body)
	}
	return t, nil
}
