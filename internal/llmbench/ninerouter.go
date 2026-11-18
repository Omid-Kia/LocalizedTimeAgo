package llmbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"time"
)

// RouterAdmin manages combos through 9router's dashboard API, which takes a dashboard session, not an API key.
type RouterAdmin struct {
	base     string
	password string
	http     *http.Client
}

// errComboNotFound reports that 9router has no combo with the requested name.
var errComboNotFound = errors.New("combo not found in 9router")

// Combo is a 9router combo: a named, ordered list of models tried in turn.
type Combo struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Models []string `json:"models"`
}

// NewRouterAdmin returns an admin client for the 9router whose OpenAI-compatible base URL is apiBase.
func NewRouterAdmin(apiBase, password string) *RouterAdmin {
	jar, _ := cookiejar.New(nil)
	return &RouterAdmin{
		base:     strings.TrimSuffix(strings.TrimRight(apiBase, "/"), "/v1"),
		password: password,
		http:     &http.Client{Jar: jar, Timeout: 30 * time.Second},
	}
}

// Configured reports whether a dashboard password is available.
func (a *RouterAdmin) Configured() bool { return a != nil && a.password != "" }

func (a *RouterAdmin) login(ctx context.Context) error {
	if !a.Configured() {
		return errors.New("9router dashboard password not configured (ninerouter-dashboard-password)")
	}
	_, err := a.do(ctx, http.MethodPost, "/api/auth/login", map[string]string{"password": a.password}, false)
	return err
}

func (a *RouterAdmin) do(ctx context.Context, method, path string, body any, retryAuth bool) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode: %w", err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, rd)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call 9router: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized && retryAuth {
		if err := a.login(ctx); err != nil {
			return nil, err
		}
		return a.do(ctx, method, path, body, false)
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return nil, fmt.Errorf("9router %s %s: %d %s", method, path, resp.StatusCode, truncate(string(out), 200))
	}
	return out, nil
}

// Combos lists all combos.
func (a *RouterAdmin) Combos(ctx context.Context) ([]Combo, error) {
	b, err := a.do(ctx, http.MethodGet, "/api/combos", nil, true)
	if err != nil {
		return nil, err
	}
	var list []Combo
	if err := json.Unmarshal(b, &list); err == nil {
		return list, nil
	}
	var wrapped struct {
		Combos []Combo `json:"combos"`
		Data   []Combo `json:"data"`
	}
	if err := json.Unmarshal(b, &wrapped); err != nil {
		return nil, fmt.Errorf("decode combos: %w", err)
	}
	if wrapped.Combos != nil {
		return wrapped.Combos, nil
	}
	return wrapped.Data, nil
}

// Combo returns the combo with the given name.
func (a *RouterAdmin) Combo(ctx context.Context, name string) (*Combo, error) {
	list, err := a.Combos(ctx)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Name == name {
			return &list[i], nil
		}
	}
	return nil, fmt.Errorf("%q: %w", name, errComboNotFound)
}

// EnsureCombo returns the named combo, creating it empty when 9router does not have it yet.
func (a *RouterAdmin) EnsureCombo(ctx context.Context, name string) (*Combo, error) {
	list, err := a.Combos(ctx)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Name == name {
			return &list[i], nil
		}
	}
	b, err := a.do(ctx, http.MethodPost, "/api/combos", map[string]any{"name": name, "models": []string{}}, true)
	if err != nil {
		return nil, fmt.Errorf("create combo %q: %w", name, err)
	}
	var c Combo
	if err := json.Unmarshal(b, &c); err != nil || c.ID == "" {
		return nil, fmt.Errorf("create combo %q: unexpected reply %s", name, truncate(string(b), 200))
	}
	return &c, nil
}

// SetModels replaces the models of the combo with the given ID.
func (a *RouterAdmin) SetModels(ctx context.Context, id string, models []string) error {
	_, err := a.do(ctx, http.MethodPut, "/api/combos/"+id, map[string]any{"models": models}, true)
	return err
}

// ModelInfo is a model listed by a provider, with the capabilities 9router reports.
type ModelInfo struct {
	ID      string `json:"id"`
	OwnedBy string `json:"owned_by"`
	Caps    struct {
		ImageOutput bool `json:"imageOutput"`
		AudioOutput bool `json:"audioOutput"`
	} `json:"capabilities"`
}

// IsChat reports whether the model answers text chat: not a combo, not an image, video or audio generator.
func (m ModelInfo) IsChat() bool {
	if m.OwnedBy == "combo" || m.Caps.ImageOutput || m.Caps.AudioOutput {
		return false
	}
	id := strings.ToLower(m.ID)
	for _, bad := range []string{"image", "video", "embed", "tts", "whisper", "rerank"} {
		if strings.Contains(id, bad) {
			return false
		}
	}
	return true
}

// ListModelInfo returns the models a provider exposes, with capabilities when the provider reports them.
func (c *Client) ListModelInfo(ctx context.Context) ([]ModelInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/models", nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	resp, err := c.send(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Data []ModelInfo `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode models: %w", err)
	}
	return out.Data, nil
}

// Ping sends one tiny request without retries and reports how long it took. Any successful completion counts:
// thinking models may spend a small budget on reasoning and return no visible text.
func (c *Client) Ping(ctx context.Context, model string, timeout time.Duration) (float64, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	a, err := c.chatOnce(ctx, model, "", "Reply with only: ok", pingTokens)
	if err != nil {
		return 0, err
	}
	return a.Secs, nil
}

const pingTokens = 512
