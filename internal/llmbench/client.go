package llmbench

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	chatTimeout  = 7 * time.Minute
	chatRetries  = 4
	retryBackoff = 6 * time.Second
	maxErrBody   = 4096
)

// APIError is a non-2xx or in-body error returned by the gateway.
type APIError struct {
	Status int
	Msg    string
}

func (e *APIError) Error() string { return e.Msg }

// Client talks to an OpenAI-compatible chat completions API.
type Client struct {
	base  string
	key   string
	http  *http.Client
	sleep func(context.Context, time.Duration) error
}

// NewClient returns a client for the gateway at base, authenticated with key.
func NewClient(base, key string) *Client {
	return &Client{base: strings.TrimRight(base, "/"), key: key, http: &http.Client{}, sleep: sleepCtx}
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model         string         `json:"model"`
	Messages      []message      `json:"messages"`
	MaxTokens     int            `json:"max_tokens"`
	Stream        bool           `json:"stream"`
	StreamOptions map[string]any `json:"stream_options,omitempty"`
}

type usage struct {
	CompletionTokens int `json:"completion_tokens"`
}

type chatResponse struct {
	Error   json.RawMessage `json:"error"`
	Usage   *usage          `json:"usage"`
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		Delta struct {
			Content          string `json:"content"`
			Reasoning        string `json:"reasoning"`
			ReasoningContent string `json:"reasoning_content"`
		} `json:"delta"`
	} `json:"choices"`
}

// Answer is one completed, non-streamed model reply.
type Answer struct {
	Content string
	Secs    float64
	Tokens  int
}

func (c *Client) post(ctx context.Context, path string, body any) (*http.Response, error) {
	buf, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(buf))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	return c.send(req)
}

func (c *Client) send(req *http.Request) (*http.Response, error) {
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call gateway: %w", err)
	}
	if resp.StatusCode >= http.StatusBadRequest {
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrBody))
		return nil, &APIError{Status: resp.StatusCode, Msg: cleanErr(resp.StatusCode, string(b))}
	}
	return resp, nil
}

// ListModels returns the sorted model IDs the gateway exposes.
func (c *Client) ListModels(ctx context.Context) ([]string, error) {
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
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode models: %w", err)
	}
	ids := make([]string, 0, len(out.Data))
	for _, m := range out.Data {
		ids = append(ids, m.ID)
	}
	sort.Strings(ids)
	return ids, nil
}

// Chat sends one non-streamed request, retrying gateway and network failures with exponential backoff.
func (c *Client) Chat(ctx context.Context, model, system, prompt string, maxTokens int) (Answer, error) {
	var err error
	for i := 0; i <= chatRetries; i++ {
		var a Answer
		if a, err = c.chatOnce(ctx, model, system, prompt, maxTokens); err == nil {
			return a, nil
		}
		if i == chatRetries || !retryable(ctx, err) {
			break
		}
		if serr := c.sleep(ctx, retryBackoff<<i); serr != nil {
			return Answer{}, serr
		}
	}
	return Answer{}, err
}

func (c *Client) chatOnce(ctx context.Context, model, system, prompt string, maxTokens int) (Answer, error) {
	ctx, cancel := context.WithTimeout(ctx, chatTimeout)
	defer cancel()
	start := time.Now()
	resp, err := c.post(ctx, "/chat/completions", chatRequest{Model: model, Messages: messages(system, prompt), MaxTokens: maxTokens})
	if err != nil {
		return Answer{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	var cr chatResponse
	if err := json.NewDecoder(resp.Body).Decode(&cr); err != nil {
		return Answer{}, fmt.Errorf("decode reply: %w", err)
	}
	if len(cr.Error) > 0 && string(cr.Error) != "null" {
		return Answer{}, &APIError{Status: http.StatusBadGateway, Msg: cleanErr(0, string(cr.Error))}
	}
	if len(cr.Choices) == 0 {
		return Answer{}, &APIError{Status: http.StatusBadGateway, Msg: "reply has no choices"}
	}
	a := Answer{Content: cr.Choices[0].Message.Content, Secs: time.Since(start).Seconds()}
	if cr.Usage != nil {
		a.Tokens = cr.Usage.CompletionTokens
	}
	return a, nil
}

// streamTiming streams one reply and measures time to first token, total time and output tokens.
func (c *Client) streamTiming(ctx context.Context, model, prompt string, maxTokens int) (ttft, total float64, tokens int, err error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	start := time.Now()
	resp, err := c.post(ctx, "/chat/completions", chatRequest{
		Model: model, Messages: messages("", prompt), MaxTokens: maxTokens, Stream: true,
		StreamOptions: map[string]any{"include_usage": true},
	})
	if err != nil {
		return 0, 0, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	chars, first := 0, -1.0
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") || strings.HasSuffix(line, "[DONE]") {
			continue
		}
		var cr chatResponse
		if json.Unmarshal([]byte(strings.TrimPrefix(line, "data:")), &cr) != nil {
			continue
		}
		if cr.Usage != nil {
			tokens = cr.Usage.CompletionTokens
		}
		for _, ch := range cr.Choices {
			n := len(ch.Delta.Content) + len(ch.Delta.Reasoning) + len(ch.Delta.ReasoningContent)
			if n > 0 && first < 0 {
				first = time.Since(start).Seconds()
			}
			chars += n
		}
	}
	if err := sc.Err(); err != nil {
		return 0, 0, 0, fmt.Errorf("read stream: %w", err)
	}
	total = time.Since(start).Seconds()
	if first < 0 {
		first = total
	}
	if tokens == 0 {
		tokens = chars / 4
	}
	return first, total, tokens, nil
}

func messages(system, prompt string) []message {
	if system == "" {
		return []message{{Role: "user", Content: prompt}}
	}
	return []message{{Role: "system", Content: system}, {Role: "user", Content: prompt}}
}

func retryable(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Status == http.StatusTooManyRequests || ae.Status >= http.StatusInternalServerError ||
			strings.Contains(ae.Msg, "upstream") || strings.Contains(ae.Msg, "timeout")
	}
	return true
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

var (
	reBracketCode = regexp.MustCompile(`\[(\d{3})\]`)
	reStatusCode  = regexp.MustCompile(`status_code\W+(\d{3})`)
	reType        = regexp.MustCompile(`type\W+:\W+([a-z_]+)`)
	reMessage     = regexp.MustCompile(`message\W+:\W+([^"\\]{6,})`)
)

// cleanErr turns a nested gateway error body into "status · type · message".
func cleanErr(status int, body string) string {
	code := ""
	if m := reBracketCode.FindAllStringSubmatch(body, -1); len(m) > 0 {
		code = m[len(m)-1][1]
	} else if m := reStatusCode.FindAllStringSubmatch(body, -1); len(m) > 0 {
		code = m[len(m)-1][1]
	} else if status > 0 {
		code = fmt.Sprint(status)
	}
	kind := ""
	if m := reType.FindAllStringSubmatch(body, -1); len(m) > 0 {
		kind = m[len(m)-1][1]
	}
	msg := ""
	for _, m := range reMessage.FindAllStringSubmatch(body, -1) {
		if !strings.HasPrefix(m[1], "[") {
			msg = strings.TrimSpace(m[1])
		}
	}
	var parts []string
	seen := map[string]bool{}
	for _, p := range []string{code, kind, msg} {
		if p != "" && !seen[p] {
			seen[p] = true
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		if len(body) > 200 {
			body = body[:200]
		}
		return strings.TrimSpace(body)
	}
	return strings.Join(parts, " · ")
}
