package llmbench

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

func TestLoadTasks(t *testing.T) {
	tasks, err := LoadTasks()
	require.NoError(t, err)
	require.Len(t, tasks, 16)
	for _, tk := range tasks {
		require.NotEmpty(t, tk.Title, tk.ID)
		require.NotEmpty(t, tk.Rubric, tk.ID)
		switch tk.Kind {
		case KindCode:
			require.Contains(t, tk.Files, "hidden_test.go", tk.ID)
			require.Contains(t, tk.Files, "reference_solution.go", tk.ID)
			require.True(t, strings.HasSuffix(tk.FullPrompt(), codeSuffix), tk.ID)
		case KindTestWrite:
			require.Contains(t, tk.Files, "impl_correct.go", tk.ID)
			require.Contains(t, tk.Files, "impl_mutant1.go", tk.ID)
		case KindJudge:
			require.Empty(t, tk.Files, tk.ID)
		default:
			t.Fatalf("%s: unknown kind %q", tk.ID, tk.Kind)
		}
	}
}

func TestExtractGo(t *testing.T) {
	cases := map[string]struct{ in, want string }{
		"go block":       {"text\n```go\npackage main\nfunc A() {}\n```\nmore", "package solution\nfunc A() {}\n"},
		"largest block":  {"```go\nx\n```\n```go\npackage p\nfunc Big() {}\n```", "package solution\nfunc Big() {}\n"},
		"no package":     {"```\nfunc A() {}\n```", "package solution\n\nfunc A() {}\n"},
		"bare file":      {"package foo\nfunc A() {}", "package solution\nfunc A() {}"},
		"no code at all": {"I cannot do that.", ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) { require.Equal(t, c.want, extractGo(c.in)) })
	}
}

func TestCombine(t *testing.T) {
	seven := 7.0
	require.Nil(t, combine(nil, &Verdict{}))
	require.InDelta(t, 7.0, *combine(nil, &Verdict{Score: &seven}), 1e-9)
	require.InDelta(t, 5.0, *combine(&TestResult{Passed: 1, Total: 2}, nil), 1e-9)
	require.InDelta(t, 0.6*5+0.4*7, *combine(&TestResult{Passed: 1, Total: 2}, &Verdict{Score: &seven}), 1e-9)
}

func TestParseVerdict(t *testing.T) {
	v, ok := parseVerdict("sure:\n{\"checklist\":[{\"item\":\"a\",\"met\":\"yes\"}],\"reasoning\":\"fine\",\"score\":12}")
	require.True(t, ok)
	require.InDelta(t, 10.0, *v.Score, 1e-9)
	require.Equal(t, "fine", v.Reasoning)
	_, ok = parseVerdict("no json here")
	require.False(t, ok)
	_, ok = parseVerdict(`{"reasoning":"missing score"}`)
	require.False(t, ok)
}

func TestCleanErr(t *testing.T) {
	body := `{"error":{"message":"[openai-compatible-chat-x/xai/grok-4.7] [502]: {\"error\":{\"message\":\"all configured keys returned permanent per-key errors (401/402/403)\",\"type\":\"upstream_credentials_exhausted\"}}"}}`
	require.Equal(t, "502 · upstream_credentials_exhausted · all configured keys returned permanent per-key errors (401/402/403)", cleanErr(0, body))
	require.Equal(t, "429", cleanErr(429, "{}"))
}

func TestParseTestJSON(t *testing.T) {
	out := strings.Join([]string{
		`{"Action":"run","Test":"TestA"}`,
		`{"Action":"output","Test":"TestA","Output":"=== RUN   TestA\n"}`,
		`{"Action":"output","Test":"TestA","Output":"    a_test.go:3: boom\n"}`,
		`{"Action":"fail","Test":"TestA"}`,
		`{"Action":"pass","Test":"TestB/sub"}`,
		`{"Action":"pass","Test":"TestB"}`,
		`./a.go:1:1: syntax error`,
	}, "\n")
	status, log := parseTestJSON(out)
	require.Equal(t, map[string]string{"TestA": "fail", "TestB": "pass"}, status)
	require.Contains(t, log, "boom")
	require.Contains(t, log, "syntax error")
	require.NotContains(t, log, "=== RUN")
}

func TestConfigFromEnv(t *testing.T) {
	t.Setenv("LLMBENCH_ENABLED", "true")
	t.Setenv("LLMBENCH_ACCESS_TOKEN", "0123456789abcdef")
	t.Setenv("LLMBENCH_PROVIDERS", "snapp=https://gw/v1, 9router=http://localhost:20128/v1")
	t.Setenv("LLMBENCH_KEY_SNAPP", "k1")
	t.Setenv("LLMBENCH_KEY_9ROUTER", "k2")
	c := ConfigFromEnv()
	require.True(t, c.Enabled)
	require.Equal(t, []Provider{{"snapp", "https://gw/v1", "k1", false}, {"9router", "http://localhost:20128/v1", "k2", false}}, c.Providers)
	require.Equal(t, "snapp:"+defaultJudge, c.Judge)
	require.NoError(t, c.Validate())

	t.Setenv("LLMBENCH_KEY_9ROUTER", "")
	require.NoError(t, ConfigFromEnv().Validate(), "a non-judge provider may have no key yet")
	t.Setenv("LLMBENCH_KEY_SNAPP", "")
	require.Error(t, ConfigFromEnv().Validate(), "the judge provider needs a key")
	t.Setenv("LLMBENCH_KEY_SNAPP", "k1")

	t.Setenv("LLMBENCH_JUDGE", "missing:model")
	require.Error(t, ConfigFromEnv().Validate())
	t.Setenv("LLMBENCH_JUDGE", "")
	t.Setenv("LLMBENCH_ACCESS_TOKEN", "short")
	require.Error(t, ConfigFromEnv().Validate())
	t.Setenv("LLMBENCH_AUTH", "off")
	require.NoError(t, ConfigFromEnv().Validate(), "no token needed with auth off")
}

func TestConfigDefaultProvider(t *testing.T) {
	t.Setenv("LLMBENCH_PROVIDERS", "")
	t.Setenv("LLMBENCH_API_KEY", "key")
	c := ConfigFromEnv()
	require.Equal(t, []Provider{{defaultProvider, defaultBaseURL, "key", false}}, c.Providers)
}

func TestHiddenProviders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	defer srv.Close()
	t.Setenv("LLMBENCH_PROVIDERS", "snapp="+srv.URL+",9router="+srv.URL)
	t.Setenv("LLMBENCH_KEY_SNAPP", "k")
	t.Setenv("LLMBENCH_HIDDEN_PROVIDERS", "snapp")
	c := ConfigFromEnv()
	require.True(t, c.Providers[0].Hidden)
	require.False(t, c.Providers[1].Hidden)

	p := NewProviders(c.Providers)
	ids, warns := p.ListModels(context.Background())
	require.Empty(t, warns)
	require.Equal(t, []string{"9router:m1"}, ids, "hidden provider stays out of the list")
	_, model, err := p.Resolve("snapp:anthropic/claude-opus-5.5")
	require.NoError(t, err, "hidden provider still serves the judge")
	require.Equal(t, "anthropic/claude-opus-5.5", model)
}

func TestProvidersResolve(t *testing.T) {
	p := NewProviders([]Provider{{Name: "snapp", BaseURL: "http://x", APIKey: "k"}})
	_, model, err := p.Resolve("snapp:zai/glm-5.3")
	require.NoError(t, err)
	require.Equal(t, "zai/glm-5.3", model)
	_, _, err = p.Resolve("zai/glm-5.3")
	require.Error(t, err)
	_, _, err = p.Resolve("other:m")
	require.Error(t, err)
}

func TestClientChatRetries(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"message":"fetch connect timeout"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"completion_tokens":3}}`))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "key")
	c.sleep = func(context.Context, time.Duration) error { return nil }
	a, err := c.Chat(context.Background(), "m", "", "hi", 10)
	require.NoError(t, err)
	require.Equal(t, "ok", a.Content)
	require.Equal(t, 3, a.Tokens)
	require.EqualValues(t, 3, calls.Load())
}

func TestClientChatDoesNotRetryClientErrors(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "key")
	c.sleep = func(context.Context, time.Duration) error { return nil }
	_, err := c.Chat(context.Background(), "m", "", "hi", 10)
	require.Error(t, err)
	require.EqualValues(t, 1, calls.Load())
}

func TestStreamTiming(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for _, l := range []string{
			`data: {"choices":[{"delta":{"reasoning":"hmm"}}]}`,
			`data: {"choices":[{"delta":{"content":"hello"}}]}`,
			`data: {"choices":[],"usage":{"completion_tokens":42}}`,
			`data: [DONE]`,
		} {
			_, _ = fmt.Fprintf(w, "%s\n\n", l)
		}
	}))
	defer srv.Close()
	ttft, total, tokens, err := NewClient(srv.URL, "k").streamTiming(context.Background(), "m", "p", 10)
	require.NoError(t, err)
	require.Equal(t, 42, tokens)
	require.LessOrEqual(t, ttft, total)
}

func TestAuth(t *testing.T) {
	tasks, err := LoadTasks()
	require.NoError(t, err)
	probed := make(chan struct{})
	close(probed)
	h := &Handler{cfg: Config{AccessToken: "0123456789abcdef", Judge: "snapp:j"}, tasks: tasks, runner: &Runner{probed: probed},
		engine: NewEngine(nil, nil, nil, "snapp:j", nil, tasks)}
	e := echo.New()
	h.Register(e)

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, Path, nil))
	require.Equal(t, http.StatusOK, rec.Code, "page itself is public")

	for _, tok := range []string{"", "wrong"} {
		rec = httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, Path+"/api/quality/tasks", nil)
		req.Header.Set(tokenHeader, tok)
		e.ServeHTTP(rec, req)
		require.Equal(t, http.StatusUnauthorized, rec.Code)
	}

	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, Path+"/api/quality/tasks?token=0123456789abcdef", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Judge string `json:"judge"`
		Tasks []Task `json:"tasks"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "snapp:j", body.Judge)
	require.Len(t, body.Tasks, 16)

	h.cfg.AuthOff = true
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, Path+"/api/quality/tasks", nil))
	require.Equal(t, http.StatusOK, rec.Code, "auth off lets requests through without a token")
}

// TestTaskHarness proves every hidden test passes on its reference solution and that the
// test-writing task's harness accepts good tests and catches every mutant.
func TestTaskHarness(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles and runs Go code")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not in PATH")
	}
	tasks, err := LoadTasks()
	require.NoError(t, err)
	e := &Engine{runner: NewRunner(context.Background(), "go", t.TempDir(), 4)}
	goodTests := "```go\npackage solution\nimport \"testing\"\nfunc TestClampFare(t *testing.T) {\n" +
		"\tcases := []struct{ name string; f, lo, hi, want int64 }{\n" +
		"\t\t{\"below\", 1, 5, 10, 5}, {\"above\", 20, 5, 10, 10}, {\"inside\", 7, 5, 10, 7},\n" +
		"\t\t{\"swapped below\", 1, 10, 5, 5}, {\"swapped above\", 20, 10, 5, 10},\n\t}\n" +
		"\tfor _, c := range cases { t.Run(c.name, func(t *testing.T) { if g := ClampFare(c.f, c.lo, c.hi); g != c.want { t.Fatalf(\"got %d\", g) } }) }\n}\n```"
	for _, tk := range tasks {
		if tk.Kind == KindJudge {
			continue
		}
		t.Run(tk.ID, func(t *testing.T) {
			t.Parallel()
			answer := "```go\n" + tk.Files["reference_solution.go"] + "```"
			if tk.Kind == KindTestWrite {
				answer = goodTests
			}
			res := e.runTests(context.Background(), tk, answer)
			require.Equal(t, res.Total, res.Passed, res.Output)
		})
	}
}

func TestCheckModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Model == "down" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream_credentials_exhausted"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"completion_tokens":1}}`))
	}))
	defer srv.Close()
	p := NewProviders([]Provider{{Name: "r", BaseURL: srv.URL, APIKey: "k"}})
	var steps atomic.Int32
	ok, down := CheckModels(context.Background(), p, []string{"r:a", "r:down", "nope:x", "r:b"}, func(HealthResult) { steps.Add(1) })
	require.Equal(t, []string{"r:a", "r:b"}, ok, "available models keep their order")
	require.Len(t, down, 2)
	require.Equal(t, "r:down", down[0].Model)
	require.Contains(t, down[0].Err, "upstream_credentials_exhausted")
	require.Equal(t, "nope:x", down[1].Model, "unknown providers count as unavailable")
	require.EqualValues(t, 4, steps.Load())
}

func TestChooseGradingAndTestsOnly(t *testing.T) {
	down := map[string]bool{"opus": true}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if down[body.Model] {
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"error":{"message":"insufficient_quota"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"completion_tokens":1}}`))
	}))
	defer srv.Close()
	p := NewProviders([]Provider{{Name: "r", BaseURL: srv.URL, APIKey: "k"}})
	tasks := []Task{{ID: "code", Kind: KindCode}, {ID: "review", Kind: KindJudge}, {ID: "tests", Kind: KindTestWrite}}
	e := NewEngine(p, nil, nil, "r:opus", []string{"r:glm", "r:qwen"}, tasks)

	g := e.ChooseGrading(context.Background())
	require.Equal(t, GradeBackup, g.Mode)
	require.Equal(t, "r:glm", g.Judge)
	require.Contains(t, g.Reason, "insufficient_quota")
	require.Len(t, e.RunTasks(nil, g), 3)

	down["glm"] = true
	g = e.ChooseGrading(context.Background())
	require.Equal(t, "r:qwen", g.Judge, "the next backup that answers is used")

	down["qwen"] = true
	g = e.ChooseGrading(context.Background())
	require.Equal(t, GradeTests, g.Mode)
	require.Empty(t, g.Judge)
	require.Equal(t, []Task{tasks[0], tasks[2]}, e.RunTasks(nil, g), "tests-only runs keep machine-checked tasks")

	down["opus"] = false
	require.Equal(t, Grading{Mode: GradeJudge, Judge: "r:opus"}, e.ChooseGrading(context.Background()))
}
