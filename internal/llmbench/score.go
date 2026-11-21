package llmbench

import (
	"errors"
	"math"
	"sort"
)

// ScoringConfig is the adjustable overall-score formula, edited on the Scoring tab and stored in Postgres.
// web/index.html applies the same formula to the config it loads, so both must stay in sync.
type ScoringConfig struct {
	// Weights of the four parts in the weighted geometric mean; they are normalised, so only ratios matter.
	WeightQuality     float64 `json:"weightQuality"`
	WeightReliability float64 `json:"weightReliability"`
	WeightSpeed       float64 `json:"weightSpeed"`
	WeightTokens      float64 `json:"weightTokens"`
	// SpeedHalfSecs is the median answer time that scores 50 on speed.
	SpeedHalfSecs float64 `json:"speedHalfSecs"`
	// TokenHalf is the average output tokens per answer that scores 50 on token use.
	TokenHalf float64 `json:"tokenHalf"`
	// CodeTestWeight is the hidden tests' share (0–1) of a code task's score; the judge gets the rest.
	CodeTestWeight float64 `json:"codeTestWeight"`
	// SpreadForZero is the average score spread across repeats at which consistency reaches 0.
	SpreadForZero float64 `json:"spreadForZero"`
	// MinTasksRanked is how many graded tasks a model needs before the agent ranks it.
	MinTasksRanked int `json:"minTasksRanked"`
}

// DefaultScoring is the formula used until someone saves another one.
func DefaultScoring() ScoringConfig {
	return ScoringConfig{WeightQuality: 0.5, WeightReliability: 0.2, WeightSpeed: 0.15, WeightTokens: 0.15,
		SpeedHalfSecs: 20, TokenHalf: 1000, CodeTestWeight: 0.6, SpreadForZero: 5, MinTasksRanked: 3}
}

// Validate rejects formulas that cannot produce a score.
func (c ScoringConfig) Validate() error {
	for _, w := range []float64{c.WeightQuality, c.WeightReliability, c.WeightSpeed, c.WeightTokens} {
		if w < 0 || math.IsNaN(w) {
			return errors.New("weights must be zero or positive")
		}
	}
	if c.WeightQuality+c.WeightReliability+c.WeightSpeed+c.WeightTokens <= 0 {
		return errors.New("at least one weight must be above zero")
	}
	if c.SpeedHalfSecs <= 0 || c.TokenHalf <= 0 || c.SpreadForZero <= 0 {
		return errors.New("speed half-point, token half-point and consistency spread must be above zero")
	}
	if c.CodeTestWeight < 0 || c.CodeTestWeight > 1 {
		return errors.New("the hidden tests' share must be between 0 and 1")
	}
	if c.MinTasksRanked < 1 {
		return errors.New("a model needs at least 1 graded task to be ranked")
	}
	return nil
}

// ResultScore recomputes one answer's 0–10 score from its hidden tests and judge verdict with this formula, so
// changing the tests' share re-scores past runs too. Answers without those details keep their stored score.
func (c ScoringConfig) ResultScore(r QualityResult) *float64 {
	if !r.OK {
		return nil
	}
	var js *float64
	if r.Judge != nil {
		js = r.Judge.Score
	}
	if r.Tests == nil || r.Tests.Total == 0 {
		if js != nil {
			return js
		}
		return r.Score
	}
	ts := maxScore * float64(r.Tests.Passed) / float64(r.Tests.Total)
	if js == nil {
		return &ts
	}
	s := c.CodeTestWeight*ts + (1-c.CodeTestWeight)*(*js)
	return &s
}

// ScoreParts are the 0–100 components of a model's overall score; nil means no data.
type ScoreParts struct {
	Quality     float64  `json:"q"`
	Reliability float64  `json:"r"`
	Speed       *float64 `json:"s"`
	Tokens      *float64 `json:"t"`
}

// ModelScore is one model's aggregated quality-run result and its 1–100 overall score.
type ModelScore struct {
	Model    string     `json:"model"`
	Overall  int        `json:"overall"`
	Parts    ScoreParts `json:"parts"`
	Avg      *float64   `json:"avg"`
	PctOfRef *float64   `json:"pct"`
	Tasks    int        `json:"tasks"`
	Attempts int        `json:"attempts"`
	Fails    int        `json:"fails"`
	Spread   *float64   `json:"spread"`
	TokAvg   *float64   `json:"tokAvg"`
	SecMed   *float64   `json:"secMed"`
}

// ScoreModels aggregates results per model and computes the overall score, best first.
// Task scores are averaged over repeats before averaging over tasks, so repeats never bias quality.
// Quality is relative to the reference model; when it is missing from the results (it is down or was not run),
// the best model present stands in as the baseline, so quality stays on the same comparable scale.
func ScoreModels(results []QualityResult, reference string, cfg ScoringConfig) []ModelScore {
	type acc struct {
		attempts, fails int
		tasks           map[string][]float64
		order           []string
		tokens, secs    []float64
	}
	by := map[string]*acc{}
	var models []string
	for _, r := range results {
		a, ok := by[r.Model]
		if !ok {
			a = &acc{tasks: map[string][]float64{}}
			by[r.Model] = a
			models = append(models, r.Model)
		}
		a.attempts++
		score := cfg.ResultScore(r)
		if score == nil {
			a.fails++
			continue
		}
		if _, seen := a.tasks[r.Task]; !seen {
			a.order = append(a.order, r.Task)
		}
		a.tasks[r.Task] = append(a.tasks[r.Task], *score)
		if r.Tokens > 0 {
			a.tokens = append(a.tokens, float64(r.Tokens))
		}
		if r.Secs > 0 {
			a.secs = append(a.secs, r.Secs)
		}
	}

	out := make([]ModelScore, 0, len(models))
	for _, m := range models {
		a := by[m]
		ms := ModelScore{Model: m, Attempts: a.attempts, Fails: a.fails, Tasks: len(a.order)}
		var means, sds []float64
		for _, t := range a.order {
			means = append(means, mean(a.tasks[t]))
			if sd, ok := stdev(a.tasks[t]); ok {
				sds = append(sds, sd)
			}
		}
		if len(means) > 0 {
			v := mean(means)
			ms.Avg = &v
		}
		if len(sds) > 0 {
			v := mean(sds)
			ms.Spread = &v
		}
		if len(a.tokens) > 0 {
			v := mean(a.tokens)
			ms.TokAvg = &v
		}
		if len(a.secs) > 0 {
			v := median(a.secs)
			ms.SecMed = &v
		}
		out = append(out, ms)
	}

	var refAvg *float64
	for _, ms := range out {
		if ms.Model == reference && ms.Avg != nil && *ms.Avg > 0 {
			refAvg = ms.Avg
		}
	}
	if refAvg == nil && len(out) > 1 {
		// The reference model is not in this run: the best model present becomes the baseline. With a single
		// model there is nothing to compare against, so quality keeps the raw 0–10 scale.
		for i := range out {
			if a := out[i].Avg; a != nil && *a > 0 && (refAvg == nil || *a > *refAvg) {
				refAvg = a
			}
		}
	}
	for i := range out {
		ms := &out[i]
		if refAvg != nil && ms.Avg != nil {
			v := *ms.Avg / *refAvg * 100
			ms.PctOfRef = &v
		}
		switch {
		case ms.Avg == nil:
			ms.Parts.Quality = 0
		case ms.PctOfRef != nil:
			ms.Parts.Quality = math.Min(100, *ms.PctOfRef)
		default:
			ms.Parts.Quality = *ms.Avg * 10
		}
		consistency := 1.0
		if ms.Spread != nil {
			consistency = math.Max(0, 1-*ms.Spread/cfg.SpreadForZero)
		}
		success := 0.0
		if ms.Attempts > 0 {
			success = float64(ms.Attempts-ms.Fails) / float64(ms.Attempts)
		}
		ms.Parts.Reliability = 100 * success * consistency
		if ms.SecMed != nil {
			v := 100 * cfg.SpeedHalfSecs / (cfg.SpeedHalfSecs + *ms.SecMed)
			ms.Parts.Speed = &v
		}
		if ms.TokAvg != nil {
			v := 100 * cfg.TokenHalf / (cfg.TokenHalf + *ms.TokAvg)
			ms.Parts.Tokens = &v
		}
		if ms.Tasks > 0 {
			ms.Overall = Overall(ms.Parts, cfg)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Overall > out[j].Overall })
	return out
}

// Overall combines score parts as a weighted geometric mean, so one weak part pulls the total down hard.
// Missing parts are left out and the remaining weights renormalised. The result is clamped to 1–100.
func Overall(p ScoreParts, cfg ScoringConfig) int {
	type part struct {
		v *float64
		w float64
	}
	q, r := p.Quality, p.Reliability
	parts := []part{{&q, cfg.WeightQuality}, {&r, cfg.WeightReliability}, {p.Speed, cfg.WeightSpeed}, {p.Tokens, cfg.WeightTokens}}
	ws, sum := 0.0, 0.0
	for _, pt := range parts {
		if pt.v == nil || pt.w == 0 {
			continue
		}
		ws += pt.w
		sum += pt.w * math.Log(math.Max(*pt.v, 1))
	}
	if ws == 0 {
		return 1
	}
	return int(math.Min(100, math.Max(1, math.Round(math.Exp(sum/ws)))))
}

func mean(xs []float64) float64 {
	s := 0.0
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

func median(xs []float64) float64 {
	v := append([]float64(nil), xs...)
	sort.Float64s(v)
	m := len(v) / 2
	if len(v)%2 == 1 {
		return v[m]
	}
	return (v[m-1] + v[m]) / 2
}

func stdev(xs []float64) (float64, bool) {
	if len(xs) < 2 {
		return 0, false
	}
	m := mean(xs)
	s := 0.0
	for _, x := range xs {
		s += (x - m) * (x - m)
	}
	return math.Sqrt(s / float64(len(xs)-1)), true
}
