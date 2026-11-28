package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/llmbench"
)

const (
	maxBenchRepeats = 5
	uploadTimeout   = 30 * time.Minute
)

var benchCmd = &cobra.Command{
	Use:   "bench",
	Short: "benchmark any OpenAI-compatible model locally and upload the answers",
	Long: `Benchmark models the server cannot reach, then let the server grade them.

"bench run" asks every quality task of llmbench to models behind any OpenAI-compatible API, with the same
prompts and token cap the server uses, and writes the answers to a file. "bench upload" sends that file to a
deployed llmbench, which grades the answers with its own judge and hidden tests and stores them as a quality
run, so the models appear in the Quality rankings as local:<model> next to the routed ones.`,
}

var benchRunCmd = &cobra.Command{
	Use:   "run",
	Short: "collect answers from local models into a bench file",
	Example: `  onboarding bench run --base-url https://api.openai.com/v1 --key $OPENAI_API_KEY \
    --model gpt-5.5 --model gpt-5.5-mini --out results.json`,
	Args: cobra.NoArgs,
	RunE: runBench,
}

var benchUploadCmd = &cobra.Command{
	Use:     "upload FILE",
	Short:   "upload a bench file to a deployed llmbench for grading",
	Example: `  onboarding bench upload results.json --server https://onboarding.example.com --token $LLMBENCH_ACCESS_TOKEN`,
	Args:    cobra.ExactArgs(1),
	RunE:    runBenchUpload,
}

var benchFlags struct {
	baseURL, key, out, tasks string
	models                   []string
	repeats, workers         int
	server, token            string
	noBaseline               bool
}

func init() {
	f := benchRunCmd.Flags()
	f.StringVar(&benchFlags.baseURL, "base-url", "", "OpenAI-compatible base URL, e.g. https://api.openai.com/v1 (required)")
	f.StringVar(&benchFlags.key, "key", "", "API key (default $LLMBENCH_LOCAL_KEY)")
	f.StringArrayVar(&benchFlags.models, "model", nil, "model ID as the API names it; repeat for more (required)")
	f.StringVar(&benchFlags.tasks, "tasks", "", "comma-separated task IDs (default all)")
	f.IntVar(&benchFlags.repeats, "repeats", 1, "answers per model and task (1-5)")
	f.IntVar(&benchFlags.workers, "workers", 4, "parallel requests")
	f.StringVar(&benchFlags.out, "out", "bench-results.json", "file to write")
	_ = benchRunCmd.MarkFlagRequired("base-url")
	_ = benchRunCmd.MarkFlagRequired("model")

	u := benchUploadCmd.Flags()
	u.StringVar(&benchFlags.server, "server", "", "llmbench server URL, without /bench (required)")
	u.StringVar(&benchFlags.token, "token", "", "llmbench access token (default $LLMBENCH_ACCESS_TOKEN)")
	u.BoolVar(&benchFlags.noBaseline, "no-baseline", false, "do not add the judge's cached answers as the baseline")
	_ = benchUploadCmd.MarkFlagRequired("server")

	benchCmd.AddCommand(benchRunCmd, benchUploadCmd)
}

func runBench(cmd *cobra.Command, _ []string) error {
	key := firstNonEmpty(benchFlags.key, os.Getenv("LLMBENCH_LOCAL_KEY"))
	if benchFlags.repeats < 1 || benchFlags.repeats > maxBenchRepeats {
		return fmt.Errorf("--repeats must be between 1 and %d", maxBenchRepeats)
	}
	all, err := llmbench.LoadTasks()
	if err != nil {
		return err
	}
	tasks, err := pickTasks(all, benchFlags.tasks)
	if err != nil {
		return err
	}
	models := make([]string, 0, len(benchFlags.models))
	for _, m := range benchFlags.models {
		models = append(models, llmbench.LocalProvider+":"+strings.TrimPrefix(m, llmbench.LocalProvider+":"))
	}
	p := llmbench.NewProviders([]llmbench.Provider{{Name: llmbench.LocalProvider, BaseURL: benchFlags.baseURL, APIKey: key}})
	w := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(w, "asking %d model(s) %d task(s) × %d\n", len(models), len(tasks), benchFlags.repeats)
	f := llmbench.Collect(cmd.Context(), p, models, tasks, benchFlags.repeats, benchFlags.workers, func(a llmbench.BenchAnswer) {
		status := "ok"
		if a.Err != "" {
			status = "err: " + a.Err
		}
		_, _ = fmt.Fprintf(w, "%-30s %-22s #%d %6.1fs %s\n", a.Model, a.Task, a.Rep, a.Secs, status)
	})
	if err := cmd.Context().Err(); err != nil {
		return fmt.Errorf("interrupted, nothing written: %w", err)
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("encode bench file: %w", err)
	}
	if err := os.WriteFile(benchFlags.out, b, 0o600); err != nil {
		return fmt.Errorf("write bench file: %w", err)
	}
	failed := 0
	for _, a := range f.Answers {
		if a.Err != "" {
			failed++
		}
	}
	_, _ = fmt.Fprintf(w, "wrote %s: %d answers, %d failed\n", benchFlags.out, len(f.Answers), failed)
	return nil
}

// pickTasks returns the tasks named in a comma-separated list, or all of them when the list is empty.
func pickTasks(all []llmbench.Task, list string) ([]llmbench.Task, error) {
	if strings.TrimSpace(list) == "" {
		return all, nil
	}
	byID := map[string]llmbench.Task{}
	for _, t := range all {
		byID[t.ID] = t
	}
	var out []llmbench.Task
	for _, id := range strings.Split(list, ",") {
		t, ok := byID[strings.TrimSpace(id)]
		if !ok {
			return nil, fmt.Errorf("unknown task %q", strings.TrimSpace(id))
		}
		out = append(out, t)
	}
	return out, nil
}

func runBenchUpload(cmd *cobra.Command, args []string) error {
	body, err := os.ReadFile(args[0])
	if err != nil {
		return fmt.Errorf("read bench file: %w", err)
	}
	token := firstNonEmpty(benchFlags.token, os.Getenv("LLMBENCH_ACCESS_TOKEN"))
	w := cmd.OutOrStdout()
	_, _ = fmt.Fprintln(w, "uploading; the server grades every answer before it replies, which can take a few minutes")
	out, err := uploadBench(cmd.Context(), benchFlags.server, token, body, !benchFlags.noBaseline)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(w, "run %s: %d answers graded (%s", out.ID, out.Answers, out.Grading.Mode)
	if out.Grading.Judge != "" {
		_, _ = fmt.Fprintf(w, " by %s", out.Grading.Judge)
	}
	_, _ = fmt.Fprintln(w, ")")
	if out.Grading.Reason != "" {
		_, _ = fmt.Fprintln(w, "note:", out.Grading.Reason)
	}
	for _, msg := range out.Warnings {
		_, _ = fmt.Fprintln(w, "warning:", msg)
	}
	return nil
}

type importResponse struct {
	ID       string           `json:"id"`
	Answers  int              `json:"answers"`
	Status   string           `json:"status"`
	Grading  llmbench.Grading `json:"grading"`
	Warnings []string         `json:"warnings"`
	Error    string           `json:"error"`
}

// uploadBench posts a bench file to a server's import endpoint and returns its reply.
func uploadBench(ctx context.Context, server, token string, body []byte, baseline bool) (importResponse, error) {
	url := strings.TrimRight(server, "/") + llmbench.Path + "/api/quality/import"
	if !baseline {
		url += "?baseline=0"
	}
	ctx, cancel := context.WithTimeout(ctx, uploadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return importResponse{}, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(llmbench.TokenHeader, token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return importResponse{}, fmt.Errorf("upload: %w (if the server got the file it may still grade and store the run; check the Quality history before re-uploading)", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return importResponse{}, fmt.Errorf("read reply: %w", err)
	}
	var out importResponse
	if jerr := json.Unmarshal(raw, &out); jerr != nil && resp.StatusCode < http.StatusBadRequest {
		return importResponse{}, fmt.Errorf("decode reply: %w", jerr)
	}
	if resp.StatusCode >= http.StatusBadRequest || out.Error != "" {
		msg := out.Error
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		if len(out.Warnings) > 0 {
			msg += " (" + strings.Join(out.Warnings, "; ") + ")"
		}
		return importResponse{}, errors.New("server refused the upload: " + resp.Status + ": " + msg)
	}
	return out, nil
}

// firstNonEmpty returns the first non-empty string.
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
