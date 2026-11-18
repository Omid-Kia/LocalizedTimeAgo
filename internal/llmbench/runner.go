package llmbench

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sirupsen/logrus"
)

const (
	testTimeout   = 90 * time.Second
	maxTestOutput = 3000
	goModFile     = "module solution\n\ngo 1.22\n"
)

// Runner compiles and tests model-written Go code in a throwaway module.
//
// The child process gets a minimal environment with no application secrets, its own process group so a
// timeout kills everything it started, and GOPROXY=off so it cannot download modules. It still runs as the
// same OS user as the server, so this limits accidents rather than providing a security boundary.
type Runner struct {
	goBin   string
	workDir string
	race    bool
	probed  chan struct{}
	slots   chan struct{}
}

// NewRunner prepares a runner and, in the background, probes whether the race detector works here.
// The probe compiles a test with a cold build cache, so it must not block server startup.
func NewRunner(ctx context.Context, goBin, workDir string, parallel int) *Runner {
	r := &Runner{goBin: goBin, workDir: workDir, race: true, probed: make(chan struct{}), slots: make(chan struct{}, max(parallel, 1))}
	go func() {
		defer close(r.probed)
		_, out, err := r.run(ctx, map[string]string{"x_test.go": "package solution\nimport \"testing\"\nfunc TestX(t *testing.T) {}\n"})
		if err != nil {
			logrus.WithError(err).WithField("output", out).Warn("llmbench: go test -race unavailable, running tests without the race detector")
			r.race = false
		}
	}()
	return r
}

// Race reports whether hidden tests run with the race detector, waiting for the startup probe.
func (r *Runner) Race() bool {
	<-r.probed
	return r.race
}

// Test writes files into a fresh module, runs go test and returns each top-level test's action and a trimmed log.
func (r *Runner) Test(ctx context.Context, files map[string]string) (map[string]string, string, error) {
	select {
	case <-r.probed:
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	return r.run(ctx, files)
}

func (r *Runner) run(ctx context.Context, files map[string]string) (map[string]string, string, error) {
	select {
	case r.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	defer func() { <-r.slots }()

	dir, err := os.MkdirTemp(r.workDir, "llmbench-")
	if err != nil {
		return nil, "", fmt.Errorf("create temp module: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	files["go.mod"] = goModFile
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(name)), []byte(body), 0o600); err != nil {
			return nil, "", fmt.Errorf("write %s: %w", name, err)
		}
	}

	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	args := []string{"test", "-json", "-count=1", "-timeout", "60s"}
	if r.race {
		args = append(args, "-race")
	}
	cmd := exec.CommandContext(ctx, r.goBin, append(args, ".")...) //nolint:gosec // binary path comes from operator configuration
	cmd.Dir = dir
	cmd.Env = r.env()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	out, runErr := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return nil, "timed out", ctx.Err()
	}
	status, log := parseTestJSON(string(out))
	if len(status) == 0 && runErr != nil {
		var ee *exec.ExitError
		if !errors.As(runErr, &ee) {
			return nil, log, fmt.Errorf("run go test: %w", runErr)
		}
		return status, log, fmt.Errorf("go test: %w", runErr)
	}
	return status, log, nil
}

func (r *Runner) env() []string {
	cgo := "0"
	if r.race {
		cgo = "1"
	}
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + r.workDir,
		"GOCACHE=" + filepath.Join(r.workDir, "llmbench-gocache"),
		"GOPATH=" + filepath.Join(r.workDir, "llmbench-gopath"),
		"GOFLAGS=-mod=mod",
		"GOPROXY=off",
		"GOTOOLCHAIN=local",
		"GOTELEMETRY=off",
		"GOMAXPROCS=2",
		"CGO_ENABLED=" + cgo,
	}
}

// parseTestJSON reads `go test -json` output into top-level test results and the interesting log lines.
func parseTestJSON(out string) (map[string]string, string) {
	status := map[string]string{}
	var lines []string
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var ev struct{ Action, Test, Output string }
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			if t := strings.TrimSpace(sc.Text()); t != "" {
				lines = append(lines, t)
			}
			continue
		}
		if ev.Test != "" && !strings.Contains(ev.Test, "/") && (ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip") {
			status[ev.Test] = ev.Action
		}
		if ev.Action == "output" {
			o := strings.TrimRight(ev.Output, "\n")
			if strings.TrimSpace(o) == "" || strings.HasPrefix(o, "=== ") || o == "PASS" {
				continue
			}
			lines = append(lines, o)
		}
	}
	log := strings.Join(lines, "\n")
	if len(log) > maxTestOutput {
		log = log[len(log)-maxTestOutput:]
	}
	return status, log
}
