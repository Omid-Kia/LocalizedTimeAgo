// Package llmbench benchmarks models behind OpenAI-compatible gateways for speed and Go coding quality.
package llmbench

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	minTokenLen     = 16
	defaultProvider = "snapp"
	defaultBaseURL  = "https://ai.snapp.tech/v1"
	defaultJudge    = "anthropic/claude-opus-5.5"
)

// Provider is one OpenAI-compatible endpoint models can be benchmarked through.
// A hidden provider is left out of the model list but can still serve the judge.
type Provider struct {
	Name    string
	BaseURL string
	APIKey  string
	Hidden  bool
}

// Config holds the benchmark settings, read from LLMBENCH_* environment variables.
type Config struct {
	Enabled     bool
	AuthOff     bool
	Providers   []Provider
	AccessToken string
	Judge       string
	// BackupJudges grade, in order, when the judge is unavailable and the agent's ranking offers no backup.
	BackupJudges []string
	GoBin        string
	WorkDir      string
}

// ConfigFromEnv reads the benchmark configuration from the environment.
//
// LLMBENCH_PROVIDERS is a comma-separated list of name=baseURL pairs, e.g.
// "snapp=https://ai.snapp.tech/v1,9router=http://localhost:20128/v1". Each provider's key comes from
// LLMBENCH_KEY_<NAME> or a file named by LLMBENCH_KEY_FILE_<NAME>. Without LLMBENCH_PROVIDERS a single
// "snapp" provider is configured from LLMBENCH_BASE_URL and LLMBENCH_API_KEY.
// LLMBENCH_HIDDEN_PROVIDERS lists providers to keep out of the model list, e.g. a gateway that another
// provider already routes to, while still allowing the judge to use it.
func ConfigFromEnv() Config {
	c := Config{
		Enabled:     os.Getenv("LLMBENCH_ENABLED") == "true",
		AuthOff:     os.Getenv("LLMBENCH_AUTH") == "off",
		AccessToken: os.Getenv("LLMBENCH_ACCESS_TOKEN"),
		GoBin:       getenv("LLMBENCH_GO", "go"),
		WorkDir:     getenv("LLMBENCH_WORKDIR", os.TempDir()),
	}
	spec := os.Getenv("LLMBENCH_PROVIDERS")
	if spec == "" {
		spec = defaultProvider + "=" + getenv("LLMBENCH_BASE_URL", defaultBaseURL)
	}
	hidden := map[string]bool{}
	for _, h := range strings.Split(os.Getenv("LLMBENCH_HIDDEN_PROVIDERS"), ",") {
		hidden[strings.TrimSpace(h)] = true
	}
	for i, part := range strings.Split(spec, ",") {
		name, url, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || name == "" || url == "" {
			continue
		}
		key := providerKey(name)
		if key == "" && i == 0 {
			key = os.Getenv("LLMBENCH_API_KEY")
		}
		c.Providers = append(c.Providers, Provider{Name: name, BaseURL: url, APIKey: key, Hidden: hidden[name]})
	}
	for _, m := range strings.Split(os.Getenv("LLMBENCH_BACKUP_JUDGES"), ",") {
		if m = strings.TrimSpace(m); m != "" {
			c.BackupJudges = append(c.BackupJudges, m)
		}
	}
	c.Judge = os.Getenv("LLMBENCH_JUDGE")
	if c.Judge == "" && len(c.Providers) > 0 {
		c.Judge = c.Providers[0].Name + ":" + defaultJudge
	}
	return c
}

// Validate reports whether the configuration is complete enough to serve the benchmark.
// Only the judge's provider must have an API key; other providers may be configured later.
func (c Config) Validate() error {
	if !c.AuthOff && len(c.AccessToken) < minTokenLen {
		return errors.New("LLMBENCH_ACCESS_TOKEN must be at least 16 characters (or set LLMBENCH_AUTH=off)")
	}
	if len(c.Providers) == 0 {
		return errors.New("no providers configured")
	}
	name, _, ok := strings.Cut(c.Judge, ":")
	if !ok || !c.hasProvider(name) {
		return fmt.Errorf("LLMBENCH_JUDGE %q must be <provider>:<model> with a configured provider", c.Judge)
	}
	for _, p := range c.Providers {
		if p.Name == name && p.APIKey == "" {
			return fmt.Errorf("judge provider %q has no API key (set LLMBENCH_KEY_%s or LLMBENCH_KEY_FILE_%s)", p.Name, envName(p.Name), envName(p.Name))
		}
	}
	return nil
}

func (c Config) hasProvider(name string) bool {
	for _, p := range c.Providers {
		if p.Name == name {
			return true
		}
	}
	return false
}

func providerKey(name string) string {
	if k := os.Getenv("LLMBENCH_KEY_" + envName(name)); k != "" {
		return k
	}
	path := os.Getenv("LLMBENCH_KEY_FILE_" + envName(name))
	if path == "" {
		return ""
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, rest)
		}
	}
	b, err := os.ReadFile(path) //nolint:gosec // path comes from operator configuration
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func envName(name string) string {
	return strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(name))
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
