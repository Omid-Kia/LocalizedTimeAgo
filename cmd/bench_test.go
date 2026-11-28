package cmd

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/llmbench"
)

func TestUploadBench(t *testing.T) {
	var gotBaseline string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/bench/api/quality/import", r.URL.Path)
		gotBaseline = r.URL.Query().Get("baseline")
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get(llmbench.TokenHeader) != "t" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid or missing access token"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"20261128-1-ab","answers":3,"grading":{"mode":"judge","judge":"snapp:j"},"warnings":["w1"]}`))
	}))
	defer srv.Close()

	_, err := uploadBench(t.Context(), srv.URL, "bad", []byte(`{}`), true)
	require.ErrorContains(t, err, "invalid or missing access token")

	out, err := uploadBench(t.Context(), srv.URL+"/", "t", []byte(`{}`), false)
	require.NoError(t, err)
	require.Equal(t, "0", gotBaseline)
	require.Equal(t, "20261128-1-ab", out.ID)
	require.Equal(t, 3, out.Answers)
	require.Equal(t, "judge", out.Grading.Mode)
	require.Equal(t, []string{"w1"}, out.Warnings)

	_, err = uploadBench(t.Context(), srv.URL, "t", []byte(`{}`), true)
	require.NoError(t, err)
	require.Empty(t, gotBaseline)
}

func TestUploadBenchErrorInBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("   \n" + `{"error":"none of the answers could be graded","warnings":["task x changed"]}`))
	}))
	defer srv.Close()
	_, err := uploadBench(t.Context(), srv.URL, "t", []byte(`{}`), true)
	require.ErrorContains(t, err, "none of the answers could be graded")
	require.ErrorContains(t, err, "task x changed")
}
