package llmbench

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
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
