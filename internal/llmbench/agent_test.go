package llmbench

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func ptr(v float64) *float64 { return &v }

func TestOverallMatchesPage(t *testing.T) {
	d := DefaultScoring()
	speed := func(sec float64) *float64 { return ptr(100 * d.SpeedHalfSecs / (d.SpeedHalfSecs + sec)) }
	tokens := func(n float64) *float64 { return ptr(100 * d.TokenHalf / (d.TokenHalf + n)) }
	cases := []struct {
		name string
		p    ScoreParts
		want int
	}{
		{"perfect", ScoreParts{100, 100, ptr(100), ptr(100)}, 100},
		{"opus-like", ScoreParts{100, 100, speed(30), tokens(1200)}, 77},
		{"good fast", ScoreParts{95, 100, speed(6), tokens(400)}, 89},
		{"fast but wrong", ScoreParts{20, 100, speed(3), tokens(200)}, 43},
		{"good but flaky", ScoreParts{95, 60, speed(6), tokens(400)}, 80},
		{"all failed", ScoreParts{0, 0, nil, nil}, 1},
	}
	for _, c := range cases {
		require.Equal(t, c.want, Overall(c.p, d), c.name)
	}
}

func TestScoreModels(t *testing.T) {
	s := func(v float64) *float64 { return &v }
	results := []QualityResult{
		{Model: "ref", Task: "a", OK: true, Score: s(10), Secs: 30, Tokens: 1200},
		{Model: "ref", Task: "b", OK: true, Score: s(10), Secs: 30, Tokens: 1200},
		{Model: "m", Task: "a", OK: true, Score: s(9), Secs: 6, Tokens: 400},
		{Model: "m", Task: "a", OK: true, Score: s(10), Secs: 6, Tokens: 400},
		{Model: "m", Task: "b", OK: true, Score: s(9.5), Secs: 6, Tokens: 400},
		{Model: "m", Task: "b", OK: false},
	}
	out := ScoreModels(results, "ref", DefaultScoring())
	require.Len(t, out, 2)
	byModel := map[string]ModelScore{out[0].Model: out[0], out[1].Model: out[1]}
	m := byModel["m"]
	require.InDelta(t, 9.5, *m.Avg, 1e-9, "repeats averaged per task first")
	require.InDelta(t, 95, *m.PctOfRef, 1e-9)
	require.Equal(t, 4, m.Attempts)
	require.Equal(t, 1, m.Fails)
	require.NotNil(t, m.Spread)
	require.InDelta(t, 100*0.75*(1-0.7071067811865476/5), m.Parts.Reliability, 1e-6)
	require.Equal(t, 77, byModel["ref"].Overall)
}

func TestScoreModelsWithoutReference(t *testing.T) {
	s := func(v float64) *float64 { return &v }
	results := []QualityResult{
		{Model: "a", Task: "t", OK: true, Score: s(8)},
		{Model: "b", Task: "t", OK: true, Score: s(4)},
	}
	out := ScoreModels(results, "down-judge", DefaultScoring())
	by := map[string]ModelScore{out[0].Model: out[0], out[1].Model: out[1]}
	require.InDelta(t, 100, *by["a"].PctOfRef, 1e-9, "best model present stands in as the baseline")
	require.InDelta(t, 50, *by["b"].PctOfRef, 1e-9)
	require.InDelta(t, 100, by["a"].Parts.Quality, 1e-9)

	one := ScoreModels(results[:1], "down-judge", DefaultScoring())
	require.Nil(t, one[0].PctOfRef, "a lone model has nothing to compare against")
	require.InDelta(t, 80, one[0].Parts.Quality, 1e-9, "quality keeps the raw 0-10 scale")
}

func TestScoringConfig(t *testing.T) {
	d := DefaultScoring()
	require.NoError(t, d.Validate())
	bad := d
	bad.WeightQuality, bad.WeightReliability, bad.WeightSpeed, bad.WeightTokens = 0, 0, 0, 0
	require.Error(t, bad.Validate())
	bad = d
	bad.CodeTestWeight = 1.5
	require.Error(t, bad.Validate())
	bad = d
	bad.SpeedHalfSecs = 0
	require.Error(t, bad.Validate())

	judge := 6.0
	r := QualityResult{OK: true, Tests: &TestResult{Passed: 4, Total: 4}, Judge: &Verdict{Score: &judge}}
	require.InDelta(t, 0.6*10+0.4*6, *d.ResultScore(r), 1e-9)
	testsOnly := d
	testsOnly.CodeTestWeight = 1
	require.InDelta(t, 10, *testsOnly.ResultScore(r), 1e-9, "tests' share re-scores past answers")
	require.Nil(t, d.ResultScore(QualityResult{OK: false}))

	qualityOnly := ScoringConfig{WeightQuality: 1, SpeedHalfSecs: 20, TokenHalf: 1000, CodeTestWeight: 0.6, SpreadForZero: 5, MinTasksRanked: 1}
	require.Equal(t, 90, Overall(ScoreParts{Quality: 90, Reliability: 10, Speed: ptr(5), Tokens: ptr(5)}, qualityOnly),
		"zero weights drop a part entirely")
	slowOK := d
	slowOK.SpeedHalfSecs = 60
	s1 := ScoreModels([]QualityResult{{Model: "m", Task: "a", OK: true, Score: ptr(9), Judge: &Verdict{Score: ptr(9)}, Secs: 30}}, "", d)
	s2 := ScoreModels([]QualityResult{{Model: "m", Task: "a", OK: true, Score: ptr(9), Judge: &Verdict{Score: ptr(9)}, Secs: 30}}, "", slowOK)
	require.Greater(t, s2[0].Overall, s1[0].Overall, "a larger speed half-point is kinder to slow models")
}

func TestMatchComboRename(t *testing.T) {
	list := []Combo{
		{ID: "q", Name: "quality", Models: []string{"m2.5", "m2.5-hs", "k2"}},
		{ID: "f", Name: "fast", Models: []string{"glm", "qwen", "m3"}},
		{ID: "a", Name: "anthro-combo", Models: []string{"anthropic/opus"}},
	}
	require.Equal(t, "a", matchCombo(list, "anthro-combo", "", nil, map[string]bool{}).ID, "exact name wins")
	require.Equal(t, "f", matchCombo(list, "snapp-fast", "f", nil, map[string]bool{}).ID,
		"a combo renamed by the user keeps its id")
	require.Equal(t, "q", matchCombo(list, "snapp-quality", "", []string{"opus", "m2.5", "m2.5-hs", "k2"}, map[string]bool{}).ID,
		"a rename without a remembered id is found by the lineup it holds")
	require.Nil(t, matchCombo(list, "my-combo", "", []string{"nothing-shared"}, map[string]bool{}), "no shared models, no match")
	require.Nil(t, matchCombo(list, "my-combo", "", nil, map[string]bool{}), "no lineup, no match")
	require.Nil(t, matchCombo(list, "snapp-quality", "", []string{"m2.5"}, map[string]bool{"q": true}),
		"a combo another spec took is not taken twice")
}

func TestNextWeekly(t *testing.T) {
	loc := time.FixedZone("TEH", 3*3600+1800)
	from := time.Date(2026, 11, 18, 12, 0, 0, 0, loc) // Wednesday
	require.Equal(t, time.Date(2026, 11, 21, 3, 0, 0, 0, loc), nextWeekly(from, time.Saturday, 3, 0))
	sat := time.Date(2026, 11, 21, 3, 0, 0, 0, loc)
	require.Equal(t, time.Date(2026, 11, 28, 3, 0, 0, 0, loc), nextWeekly(sat, time.Saturday, 3, 0), "strictly after")
	d, h, m, err := parseWeekly("Sat 03:30")
	require.NoError(t, err)
	require.Equal(t, []int{int(time.Saturday), 3, 30}, []int{int(d), h, m})
	_, _, _, err = parseWeekly("someday")
	require.Error(t, err)
}

func TestHealthWindowAndSchedule(t *testing.T) {
	loc := time.FixedZone("TEH", 3*3600+1800)
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 11, day, hour, minute, 0, 0, loc) } // Nov 21 2026 is a Saturday
	w, err := parseWindow("sat 01:00-wed 20:00")
	require.NoError(t, err)
	require.False(t, w.Contains(at(21, 0, 59)), "Saturday before 01:00")
	require.True(t, w.Contains(at(21, 1, 0)), "Saturday 01:00")
	require.True(t, w.Contains(at(22, 12, 0)), "Sunday")
	require.True(t, w.Contains(at(25, 20, 0)), "Wednesday 20:00 is the last slot")
	require.False(t, w.Contains(at(25, 20, 1)), "after Wednesday 20:00")
	require.False(t, w.Contains(at(26, 12, 0)), "Thursday")
	require.False(t, w.Contains(at(27, 12, 0)), "Friday")
	none, err := parseWindow("always")
	require.NoError(t, err)
	require.True(t, none.Contains(at(26, 12, 0)))
	_, err = parseWindow("sat-wed")
	require.Error(t, err)

	a := &Agent{cfg: AgentConfig{HealthEvery: time.Hour, HealthWindow: w}}
	require.Equal(t, at(24, 15, 0), a.NextHealth(at(24, 14, 34), at(24, 14, 5)), "hourly checks land on the hour")
	require.Equal(t, at(24, 14, 0), a.NextHealth(at(24, 14, 34), at(24, 13, 5)), "missed slot is due now")
	require.Equal(t, at(25, 20, 0), a.NextHealth(at(25, 19, 30), at(25, 19, 0)), "Wednesday 20:00 runs")
	require.Equal(t, at(28, 1, 0), a.NextHealth(at(25, 20, 30), at(25, 20, 0)), "then nothing until Saturday 01:00")
	require.Equal(t, at(28, 1, 0), a.NextHealth(at(27, 10, 0), at(25, 20, 0)), "Friday waits for Saturday")
}

func TestShortDuration(t *testing.T) {
	require.Equal(t, "1h", shortDuration(time.Hour))
	require.Equal(t, "30m", shortDuration(30*time.Minute))
	require.Equal(t, "1h30m", shortDuration(90*time.Minute))
}

func TestDesiredCombo(t *testing.T) {
	a := &Agent{cfg: AgentConfig{Provider: "9router", Pinned: "snapp/anthropic/claude-opus-5.5"}}
	overall := ComboSpec{Name: "c", RankBy: RankOverall, Pinned: true, Size: 3}
	r := Ranking{Scores: []ModelScore{
		{Model: "9router:a", Overall: 90}, {Model: "9router:b", Overall: 85},
		{Model: "9router:c", Overall: 80}, {Model: "9router:d", Overall: 70},
	}}
	health := func(down ...string) HealthReport {
		h := HealthReport{}
		for _, m := range []string{"a", "b", "c", "d", "snapp/anthropic/claude-opus-5.5"} {
			ok := true
			for _, d := range down {
				ok = ok && m != d
			}
			h.Results = append(h.Results, HealthResult{Model: m, OK: ok})
		}
		return h
	}
	require.Equal(t, []string{"snapp/anthropic/claude-opus-5.5", "a", "b", "c"}, a.Desired(overall, r, health()))
	require.Equal(t, []string{"snapp/anthropic/claude-opus-5.5", "a", "d", "c"}, a.Desired(overall, r, health("b")), "dead model swapped in place for the next best")
	require.Equal(t, []string{"a", "b", "c"}, a.Desired(overall, r, health("snapp/anthropic/claude-opus-5.5")), "pinned model skipped while down")
	unpinned := overall
	unpinned.Pinned = false
	require.Equal(t, []string{"a", "b", "c"}, a.Desired(unpinned, r, health()), "spec without pin")
}

func TestHealthSwapAndReturn(t *testing.T) {
	a := &Agent{cfg: AgentConfig{Provider: "9router", Pinned: "opus"}}
	spec := ComboSpec{Name: "c", RankBy: RankOverall, Pinned: true, Size: 3}
	r := Ranking{Scores: []ModelScore{{Model: "9router:a", Overall: 90}, {Model: "9router:b", Overall: 85},
		{Model: "9router:c", Overall: 80}, {Model: "9router:d", Overall: 70}, {Model: "9router:e", Overall: 60}}}
	lineup := []string{"opus", "a", "b", "c"}
	h := func(down ...string) HealthReport {
		rep := HealthReport{}
		for _, m := range []string{"opus", "a", "b", "c", "d", "e"} {
			rep.Results = append(rep.Results, HealthResult{Model: m, OK: !slices.Contains(down, m)})
		}
		return rep
	}
	require.Equal(t, lineup, a.HealthAdjust(spec, lineup, r, h()), "all healthy: lineup as approved")
	require.Equal(t, []string{"opus", "d", "b", "c"}, a.HealthAdjust(spec, lineup, r, h("a")), "a down: next best stands in at its place")
	require.Equal(t, []string{"opus", "d", "e", "c"}, a.HealthAdjust(spec, lineup, r, h("a", "b")), "two down: two stand-ins in rank order")
	require.Equal(t, []string{"opus", "a", "b"}, a.HealthAdjust(spec, lineup, r, h("c", "d", "e")), "no stand-in left: member dropped")
	require.Equal(t, []string{"a", "b", "c"}, a.HealthAdjust(spec, lineup, r, h("opus")), "pinned model left out without a stand-in")
	require.Equal(t, lineup, a.HealthAdjust(spec, lineup, r, h()), "recovered members return")
	require.Equal(t, []string{"opus", "x", "a"}, a.HealthAdjust(spec, []string{"opus", "x", "a"}, r, h()), "unchecked models are kept")

	require.Equal(t, "health: a down; standing in: d", describeSwap(lineup, []string{"opus", "d", "b", "c"}))
	require.Equal(t, "health: all lineup members back", describeSwap(lineup, lineup))
	require.Equal(t, "health: c down", describeSwap(lineup, []string{"opus", "a", "b"}))
}

func TestRank(t *testing.T) {
	sc := func(m string, overall int, q, r, speed float64) ModelScore {
		return ModelScore{Model: m, Overall: overall, Parts: ScoreParts{Quality: q, Reliability: r, Speed: ptr(speed)}}
	}
	scores := []ModelScore{
		sc("balanced", 90, 92, 100, 70),
		sc("smart-slow", 80, 100, 100, 30),
		sc("fast-ok", 85, 88, 100, 95),
		sc("fast-dumb", 60, 50, 100, 99),
	}
	names := func(l []ModelScore) []string {
		var out []string
		for _, s := range l {
			out = append(out, s.Model)
		}
		return out
	}
	require.Equal(t, []string{"balanced", "fast-ok", "smart-slow", "fast-dumb"}, names(Rank(scores, ComboSpec{RankBy: RankOverall})))
	require.Equal(t, []string{"smart-slow", "balanced", "fast-ok", "fast-dumb"}, names(Rank(scores, ComboSpec{RankBy: RankQuality})))
	require.Equal(t, []string{"fast-ok", "balanced", "smart-slow"}, names(Rank(scores, ComboSpec{RankBy: RankSpeed, MinQuality: 85})),
		"speed combo drops models below the quality floor")
	require.Equal(t, []string{"fast-ok", "fast-dumb"}, names(Rank(scores, ComboSpec{RankBy: RankOverall, Match: "fast-"})),
		"match keeps only matching models")

	a := &Agent{cfg: AgentConfig{Provider: "9router", Pinned: "snapp/anthropic/claude-opus-5.5"}}
	r := Ranking{Scores: []ModelScore{{Model: "9router:snapp/zai/glm", Overall: 99}, {Model: "9router:snapp/anthropic/claude-sonnet", Overall: 90}}}
	h := HealthReport{Results: []HealthResult{{Model: "snapp/zai/glm", OK: true}, {Model: "snapp/anthropic/claude-sonnet", OK: true}, {Model: "snapp/anthropic/claude-opus-5.5", OK: true}}}
	require.Equal(t, []string{"snapp/anthropic/claude-opus-5.5", "snapp/anthropic/claude-sonnet"},
		a.Desired(ComboSpec{RankBy: RankOverall, Pinned: true, Match: "anthropic/", Size: 5}, r, h), "anthropic-only combo")
	require.Equal(t, []string{"snapp/zai/glm"},
		a.Desired(ComboSpec{RankBy: RankOverall, Pinned: true, Match: "zai/", Size: 5}, r, h), "pinned model skipped when it does not match")
}

func TestAgentConfigCombos(t *testing.T) {
	t.Setenv("LLMBENCH_AGENT_COMBOS", `[{"name":"q","rankBy":"quality","pinned":true},{"name":"f","rankBy":"speed"}]`)
	c, err := AgentConfigFromEnv()
	require.NoError(t, err)
	require.Len(t, c.Combos, 2)
	require.Equal(t, 5, c.Combos[0].Size, "size defaults to LLMBENCH_AGENT_SIZE")
	require.InDelta(t, defaultMinQuality, c.Combos[1].MinQuality, 1e-9, "speed combos get a quality floor")

	t.Setenv("LLMBENCH_AGENT_COMBOS", `[{"name":"x","rankBy":"cheapest"}]`)
	_, err = AgentConfigFromEnv()
	require.Error(t, err)
	t.Setenv("LLMBENCH_AGENT_COMBOS", "")
	c, err = AgentConfigFromEnv()
	require.NoError(t, err)
	require.Equal(t, []ComboSpec{{Name: "snapp-combo", RankBy: RankOverall, Pinned: true, Size: 5}}, c.Combos)
}

func TestModelInfoIsChat(t *testing.T) {
	var combo, img, chat ModelInfo
	combo.ID, combo.OwnedBy = "snapp-combo", "combo"
	img.ID = "snapp/image/seedream-v4"
	chat.ID = "snapp/zai/glm-5.3"
	require.False(t, combo.IsChat())
	require.False(t, img.IsChat())
	require.True(t, chat.IsChat())
}

func TestRouterAdmin(t *testing.T) {
	var put []string
	logins := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/auth/login":
			var b map[string]string
			_ = json.NewDecoder(r.Body).Decode(&b)
			if b["password"] != "pw" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			logins++
			http.SetCookie(w, &http.Cookie{Name: "auth_token", Value: "s", Path: "/"})
		case func() bool { c, err := r.Cookie("auth_token"); return err != nil || c.Value != "s" }():
			w.WriteHeader(http.StatusUnauthorized)
		case r.Method == http.MethodGet && r.URL.Path == "/api/combos":
			_, _ = w.Write([]byte(`[{"id":"c1","name":"snapp-combo","models":["x"]}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/combos":
			var b struct{ Name string }
			_ = json.NewDecoder(r.Body).Decode(&b)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"c2","name":"` + b.Name + `","models":[]}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/combos/c1":
			var b struct{ Models []string }
			_ = json.NewDecoder(r.Body).Decode(&b)
			put = b.Models
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	a := NewRouterAdmin(srv.URL+"/v1", "pw")
	c, err := a.Combo(context.Background(), "snapp-combo")
	require.NoError(t, err)
	require.Equal(t, []string{"x"}, c.Models)
	require.NoError(t, a.SetModels(context.Background(), c.ID, []string{"a", "b"}))
	require.Equal(t, []string{"a", "b"}, put)
	require.Equal(t, 1, logins, "session cookie reused after the first login")
	created, err := a.EnsureCombo(context.Background(), "snapp-fast")
	require.NoError(t, err)
	require.Equal(t, "c2", created.ID, "missing combo is created")

	_, err = NewRouterAdmin(srv.URL, "wrong").Combo(context.Background(), "snapp-combo")
	require.Error(t, err)
	require.False(t, NewRouterAdmin(srv.URL, "").Configured())
}
