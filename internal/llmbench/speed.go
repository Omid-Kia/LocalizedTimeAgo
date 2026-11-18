package llmbench

import (
	"context"
	"errors"
)

// DefaultSpeedPrompt is the prompt used when a speed run does not supply one.
const DefaultSpeedPrompt = "Write a Go function that reverses a UTF-8 string. Code only."

// SpeedResult is one model's averaged timing over its successful runs.
type SpeedResult struct {
	Model  string  `json:"model"`
	OK     bool    `json:"ok"`
	Succ   int     `json:"succ"`
	Runs   int     `json:"runs"`
	TTFT   float64 `json:"ttft,omitempty"`
	Total  float64 `json:"total,omitempty"`
	TPS    float64 `json:"tps,omitempty"`
	Tokens float64 `json:"tokens,omitempty"`
	Err    string  `json:"err,omitempty"`
}

// BenchSpeed streams the prompt runs times through the model and averages the successful timings.
// Throughput is output tokens over total time, because gateways often buffer and burst the stream.
func BenchSpeed(ctx context.Context, p *Providers, model string, runs int, prompt string, maxTokens int) SpeedResult {
	r := SpeedResult{Model: model, Runs: runs}
	c, id, err := p.Resolve(model)
	if err != nil {
		r.Err = err.Error()
		return r
	}
	var lastErr error
	for i := 0; i < runs; i++ {
		ttft, total, tokens, err := c.streamTiming(ctx, id, prompt, maxTokens)
		if err != nil {
			lastErr = err
			continue
		}
		r.Succ++
		r.TTFT += ttft
		r.Total += total
		r.Tokens += float64(tokens)
		if total > 0 {
			r.TPS += float64(tokens) / total
		}
	}
	if r.Succ == 0 {
		if lastErr == nil {
			lastErr = errors.New("no runs")
		}
		r.Err = lastErr.Error()
		return r
	}
	n := float64(r.Succ)
	r.OK, r.TTFT, r.Total, r.Tokens, r.TPS = true, r.TTFT/n, r.Total/n, r.Tokens/n, r.TPS/n
	return r
}
