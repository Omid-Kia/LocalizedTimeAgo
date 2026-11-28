package llmbench

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestTaskHashStable(t *testing.T) {
	task := Task{ID: "t1", Kind: KindJudge, Prompt: "explain channels"}
	h := TaskHash(task)
	require.Len(t, h, 16)
	require.Equal(t, h, TaskHash(task))
	task.Prompt = "explain mutexes"
	require.NotEqual(t, h, TaskHash(task))
}

// chatServer answers "ok" for model m1 and refuses every other model with a non-retryable 400.
func chatServer(t *testing.T, seen *[]chatRequest, mu *sync.Mutex) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		mu.Lock()
		*seen = append(*seen, req)
		mu.Unlock()
		if req.Model != "m1" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"unknown model"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "ok"}}},
			"usage":   map[string]any{"completion_tokens": 3},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCollect(t *testing.T) {
	tasks, err := LoadTasks()
	require.NoError(t, err)
	tasks = tasks[:2]
	var (
		seen []chatRequest
		mu   sync.Mutex
	)
	srv := chatServer(t, &seen, &mu)
	p := NewProviders([]Provider{{Name: LocalProvider, BaseURL: srv.URL, APIKey: "k"}})

	f := Collect(t.Context(), p, []string{"local:m1", "local:m2"}, tasks, 2, 4, nil)

	require.Equal(t, BenchFileVersion, f.Version)
	require.Len(t, f.Tasks, 2)
	for i, bt := range f.Tasks {
		require.Equal(t, tasks[i].ID, bt.ID)
		require.Equal(t, TaskHash(tasks[i]), bt.Hash)
	}
	require.Len(t, f.Answers, 8)
	reps := map[string][]int{}
	for _, a := range f.Answers {
		reps[a.Model+"|"+a.Task] = append(reps[a.Model+"|"+a.Task], a.Rep)
		switch a.Model {
		case "local:m1":
			require.Equal(t, "ok", a.Answer)
			require.Empty(t, a.Err)
		case "local:m2":
			require.NotEmpty(t, a.Err)
			require.Empty(t, a.Answer)
		default:
			t.Fatalf("unexpected model %q", a.Model)
		}
	}
	for k, r := range reps {
		require.Equal(t, []int{0, 1}, r, k)
	}

	prompts := map[string]bool{}
	for _, task := range tasks {
		prompts[task.FullPrompt()] = true
	}
	for _, req := range seen {
		require.Equal(t, candidateTokens, req.MaxTokens)
		require.True(t, prompts[req.Messages[len(req.Messages)-1].Content], "prompt must be the task's FullPrompt")
	}
}

// importEngine builds an engine over the given tasks with a mocked store that holds no cached references.
func importEngine(t *testing.T, tasks []Task) *Engine {
	t.Helper()
	sqlDB, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	mock.MatchExpectationsInOrder(false)
	for range 8 {
		mock.ExpectQuery(".*").WillReturnRows(sqlmock.NewRows([]string{"task_id"}))
		mock.ExpectBegin()
		mock.ExpectExec(".*").WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectCommit()
	}
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB, PreferSimpleProtocol: true}),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	runner := NewRunner(t.Context(), "go", os.TempDir(), 2)
	return NewEngine(NewProviders(nil), runner, NewStore(db), "snapp:judge", nil, tasks)
}

func TestRunImported(t *testing.T) {
	hidden := "package solution\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"wrong sum\")\n\t}\n}\n"
	add := Task{ID: "c1", Kind: KindCode, Prompt: "write Add", Files: map[string]string{"hidden_test.go": hidden}}
	stale := Task{ID: "c2", Kind: KindCode, Prompt: "write Sub", Files: map[string]string{"hidden_test.go": hidden}}
	e := importEngine(t, []Task{add, stale})
	good := "```go\npackage solution\n\nfunc Add(a, b int) int { return a + b }\n```"
	f := BenchFile{
		Version: BenchFileVersion,
		Tasks:   []BenchTask{{ID: "c1", Hash: TaskHash(add)}, {ID: "c2", Hash: "stale"}, {ID: "zz", Hash: "x"}},
		Answers: []BenchAnswer{
			{Model: "local:m1", Task: "c1", Answer: good, Secs: 1.5, Tokens: 20},
			{Model: "local:m1", Task: "c2", Answer: good},
			{Model: "local:m2", Task: "c1", Err: "gateway said no"},
			{Model: "m3", Task: "c1", Answer: good},
		},
	}
	var emitted atomic.Int32
	_, results, warnings := e.RunImported(t.Context(), Grading{Mode: GradeTests}, f, true, 2, func(ev string, _ any) {
		if ev == "result" {
			emitted.Add(1)
		}
	})

	require.Len(t, warnings, 3)
	require.Contains(t, strings.Join(warnings, "\n"), "task c2 changed since")
	require.Contains(t, strings.Join(warnings, "\n"), "unknown task zz")
	require.Contains(t, strings.Join(warnings, "\n"), `"m3"`)
	require.Len(t, results, 2)
	require.Equal(t, int32(2), emitted.Load())
	byModel := map[string]QualityResult{}
	for _, r := range results {
		require.Equal(t, "c1", r.Task)
		byModel[r.Model] = r
	}
	ok := byModel["local:m1"]
	require.True(t, ok.OK)
	require.NotNil(t, ok.Tests)
	require.Equal(t, 1, ok.Tests.Passed, ok.Tests.Output)
	require.NotNil(t, ok.Score)
	require.InDelta(t, maxScore, *ok.Score, 0.001)
	require.InDelta(t, 1.5, ok.Secs, 0.001)
	failed := byModel["local:m2"]
	require.False(t, failed.OK)
	require.Equal(t, "gateway said no", failed.Err)
	require.Nil(t, failed.Tests)
	require.Nil(t, failed.Judge)
	require.Nil(t, failed.Score)
}

func TestRunImportedWarnsAboutAnswersWithoutTask(t *testing.T) {
	add := Task{ID: "c1", Kind: KindCode, Prompt: "write Add", Files: map[string]string{"hidden_test.go": "package solution\n"}}
	e := importEngine(t, []Task{add})
	f := BenchFile{Version: BenchFileVersion, Tasks: []BenchTask{{ID: "c1", Hash: TaskHash(add)}},
		Answers: []BenchAnswer{{Model: "local:m1", Task: "c9", Answer: "x"}, {Model: "local:m1", Task: "c9", Rep: 1, Answer: "x"}}}
	_, results, warnings := e.RunImported(t.Context(), Grading{Mode: GradeTests}, f, false, 2, func(string, any) {})
	require.Empty(t, results)
	require.Equal(t, []string{"answers to task c9 were skipped: the file does not list that task"}, warnings)
}

func TestRunImportedWarnsWhenReferenceFails(t *testing.T) {
	task := Task{ID: "j1", Kind: KindJudge, Prompt: "explain"}
	e := importEngine(t, []Task{task}) // no providers: the judge cannot write the reference
	f := BenchFile{Version: BenchFileVersion, Tasks: []BenchTask{{ID: "j1", Hash: TaskHash(task)}},
		Answers: []BenchAnswer{{Model: "local:m1", Task: "j1", Answer: "x"}}}
	_, results, warnings := e.RunImported(t.Context(), Grading{Mode: GradeJudge, Judge: "snapp:judge"}, f, false, 2, func(string, any) {})
	require.Empty(t, results)
	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0], "reference for j1 failed")
}

// TestRunImportedJudge grades with a judge: the judge writes the reference, grades the local answer, and its own
// answer is added as the baseline.
func TestRunImportedJudge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]any{
			"content": `{"score": 8, "reasoning": "solid", "checklist": []}`}}}})
	}))
	t.Cleanup(srv.Close)
	task := Task{ID: "j1", Kind: KindJudge, Prompt: "explain"}
	e := importEngine(t, []Task{task})
	e.providers = NewProviders([]Provider{{Name: "snapp", BaseURL: srv.URL, APIKey: "k"}})
	f := BenchFile{Version: BenchFileVersion, Tasks: []BenchTask{{ID: "j1", Hash: TaskHash(task)}},
		Answers: []BenchAnswer{{Model: "local:m1", Task: "j1", Answer: "channels pass values"}}}
	_, results, warnings := e.RunImported(t.Context(), Grading{Mode: GradeJudge, Judge: "snapp:judge"}, f, true, 2, func(string, any) {})
	require.Empty(t, warnings)
	require.Len(t, results, 2)
	for _, r := range results {
		require.True(t, r.OK, r.Model)
		require.NotNil(t, r.Judge, r.Model)
		require.InDelta(t, 8, *r.Score, 0.001, r.Model)
	}
	models := []string{results[0].Model, results[1].Model}
	require.ElementsMatch(t, []string{"local:m1", "snapp:judge"}, models)
}
