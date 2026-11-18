package llmbench

import (
	"math"
	"sort"
)

// Score weights and half-points; web/index.html computes the same score for the page and must stay in sync.
const (
	weightQuality     = 0.5
	weightReliability = 0.2
	weightSpeed       = 0.15
	weightTokens      = 0.15
	speedHalfSecs     = 20.0
	tokenHalf         = 1000.0
	spreadForZero     = 5.0
)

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
// Quality is relative to the reference model when it is in the results.
func ScoreModels(results []QualityResult, reference string) []ModelScore {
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
		if !r.OK || r.Score == nil {
			a.fails++
			continue
		}
		if _, seen := a.tasks[r.Task]; !seen {
			a.order = append(a.order, r.Task)
		}
		a.tasks[r.Task] = append(a.tasks[r.Task], *r.Score)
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
			consistency = math.Max(0, 1-*ms.Spread/spreadForZero)
		}
		success := 0.0
		if ms.Attempts > 0 {
			success = float64(ms.Attempts-ms.Fails) / float64(ms.Attempts)
		}
		ms.Parts.Reliability = 100 * success * consistency
		if ms.SecMed != nil {
			v := 100 * speedHalfSecs / (speedHalfSecs + *ms.SecMed)
			ms.Parts.Speed = &v
		}
		if ms.TokAvg != nil {
			v := 100 * tokenHalf / (tokenHalf + *ms.TokAvg)
			ms.Parts.Tokens = &v
		}
		ms.Overall = Overall(ms.Parts)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Overall > out[j].Overall })
	return out
}

// Overall combines score parts as a weighted geometric mean, so one weak part pulls the total down hard.
// Missing parts are left out and the remaining weights renormalised. The result is clamped to 1–100.
func Overall(p ScoreParts) int {
	type part struct {
		v *float64
		w float64
	}
	q, r := p.Quality, p.Reliability
	parts := []part{{&q, weightQuality}, {&r, weightReliability}, {p.Speed, weightSpeed}, {p.Tokens, weightTokens}}
	ws, sum := 0.0, 0.0
	for _, pt := range parts {
		if pt.v == nil {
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
