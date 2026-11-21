package llmbench

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// judgeHandler builds a handler whose provider serves the given model IDs, backed by a mocked database.
func judgeHandler(t *testing.T, ids ...string) (*echo.Echo, *Handler) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		data := make([]map[string]any, 0, len(ids))
		for _, id := range ids {
			data = append(data, map[string]any{"id": id})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)

	sqlDB, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	// Gorm wraps writes in transactions; any statement is fine here.
	mock.MatchExpectationsInOrder(false)
	for i := 0; i < 12; i++ {
		mock.ExpectBegin()
		mock.ExpectExec(".*").WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectCommit()
	}
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB, PreferSimpleProtocol: true}),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)

	cfg := Config{
		AccessToken: "0123456789abcdef", Judge: "snapp:anthropic/claude-opus-5.5",
		Providers: []Provider{{Name: "snapp", BaseURL: srv.URL, APIKey: "k"}},
	}
	h, err := New(t.Context(), cfg, db)
	require.NoError(t, err)
	e := echo.New()
	h.Register(e)
	return e, h
}

func putJudge(t *testing.T, e *echo.Echo, judge string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, Path+"/api/judge", strings.NewReader(`{"judge":"`+judge+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(tokenHeader, "0123456789abcdef")
	e.ServeHTTP(rec, req)
	return rec
}

func TestJudgePut(t *testing.T) {
	e, h := judgeHandler(t, "snapp/anthropic/claude-opus-5.5")

	// The provider lists the model: accepted.
	rec := putJudge(t, e, "snapp:snapp/anthropic/claude-opus-5.5")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "snapp:snapp/anthropic/claude-opus-5.5", h.engine.Judge())

	// A model the provider does not list is still accepted (it may just be down): a warning, not a refusal.
	rec = putJudge(t, e, "snapp:snapp/zai/glm-5.3")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var out struct {
		Judge   string `json:"judge"`
		Warning string `json:"warning"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.Equal(t, "snapp:snapp/zai/glm-5.3", out.Judge)
	require.Contains(t, out.Warning, "does not offer model")
	require.Equal(t, "snapp:snapp/zai/glm-5.3", h.engine.Judge())
}

func TestJudgePutRejectsUnknownProvider(t *testing.T) {
	e, _ := judgeHandler(t, "snapp/anthropic/claude-opus-5.5")
	rec := putJudge(t, e, "nope:some/model")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	rec = putJudge(t, e, "no-provider")
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestJudgeModelsIncludeHiddenProvider(t *testing.T) {
	e, _ := judgeHandler(t, "snapp/anthropic/claude-opus-5.5")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, Path+"/api/quality/tasks", nil)
	req.Header.Set(tokenHeader, "0123456789abcdef")
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	var out struct {
		JudgeModels []string `json:"judgeModels"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.Contains(t, out.JudgeModels, "snapp:snapp/anthropic/claude-opus-5.5")
}
