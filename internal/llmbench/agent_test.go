package llmbench

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func ptr(v float64) *float64 { return &v }

func TestOverallMatchesPage(t *testing.T) {
	speed := func(sec float64) *float64 { return ptr(100 * speedHalfSecs / (speedHalfSecs + sec)) }
	tokens := func(n float64) *float64 { return ptr(100 * tokenHalf / (tokenHalf + n)) }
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
		require.Equal(t, c.want, Overall(c.p), c.name)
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
	out := ScoreModels(results, "ref")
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

func TestShortDuration(t *testing.T) {
	require.Equal(t, "1h", shortDuration(time.Hour))
	require.Equal(t, "30m", shortDuration(30*time.Minute))
	require.Equal(t, "1h30m", shortDuration(90*time.Minute))
}

func TestDesiredCombo(t *testing.T) {
	a := &Agent{cfg: AgentConfig{Provider: "9router", Size: 3, Pinned: "snapp/anthropic/claude-opus-5.5"}}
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
	require.Equal(t, []string{"snapp/anthropic/claude-opus-5.5", "a", "b", "c"}, a.Desired(r, health()))
	require.Equal(t, []string{"snapp/anthropic/claude-opus-5.5", "a", "c", "d"}, a.Desired(r, health("b")), "dead model swapped for next best")
	require.Equal(t, []string{"a", "b", "c"}, a.Desired(r, health("snapp/anthropic/claude-opus-5.5")), "pinned model skipped while down")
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

	_, err = NewRouterAdmin(srv.URL, "wrong").Combo(context.Background(), "snapp-combo")
	require.Error(t, err)
	require.False(t, NewRouterAdmin(srv.URL, "").Configured())
}
