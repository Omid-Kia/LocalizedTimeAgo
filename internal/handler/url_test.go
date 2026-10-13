package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/suite"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/model"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/repository"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/service"
)

type mockShortener struct {
	shortenModel model.URLModel
	shortenErr   error
	resolveModel model.URLModel
	resolveErr   error
	longURL      string
	code         string
}

const testBaseURL = "http://localhost:8080"
const testLongURL = "https://snapp.ir"
const testCode = "ABCDEF"

var _ URLShortener = (*mockShortener)(nil)

func (s *mockShortener) Shorten(ctx context.Context, longURL string) (model.URLModel, error) {
	s.longURL = longURL
	return s.shortenModel, s.shortenErr
}

func (s *mockShortener) Resolve(ctx context.Context, code string) (model.URLModel, error) {
	s.code = code
	return s.resolveModel, s.resolveErr
}

type URLHandlerSuite struct {
	suite.Suite
	echo *echo.Echo
	svc  *mockShortener
	h    *URLHandler
}

func TestURLHandlerSuite(t *testing.T) {
	suite.Run(t, new(URLHandlerSuite))
}

func (s *URLHandlerSuite) mockModel() model.URLModel {
	return model.URLModel{Code: testCode, LongURL: testLongURL}
}

func (s *URLHandlerSuite) SetupTest() {
	s.echo = echo.New()
	s.svc = &mockShortener{shortenModel: s.mockModel(), resolveModel: s.mockModel()}
	s.h = NewURLHandler(s.svc, testBaseURL)
}

// --------------- Helper -----------
func (s *URLHandlerSuite) postJSON(body string) (echo.Context, *httptest.ResponseRecorder) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/urls", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	return s.echo.NewContext(req, rec), rec
}

func (s *URLHandlerSuite) getCode(code string) (echo.Context, *httptest.ResponseRecorder) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	ctx := s.echo.NewContext(req, rec)
	ctx.SetPath("/:code")
	ctx.SetParamNames("code")
	ctx.SetParamValues(code)
	return ctx, rec
}

func (s *URLHandlerSuite) decodeError(rec *httptest.ResponseRecorder) errorResponse {
	var got errorResponse
	s.Require().NoError(json.Unmarshal(rec.Body.Bytes(), &got))
	return got
}

func shorted(code string) string {
	return testBaseURL + "/" + code
}

func (s *URLHandlerSuite) TestCreateSucceeds() {
	body := fmt.Sprintf(`{"url":%q}`, testLongURL)
	c, rec := s.postJSON(body)
	s.Require().NoError(s.h.Create(c))
	s.Require().Equal(http.StatusCreated, rec.Code)

	var got createURLResponse
	s.Require().NoError(json.Unmarshal(rec.Body.Bytes(), &got))
	s.Require().Equal(createURLResponse{
		Code:     testCode,
		LongURL:  testLongURL,
		ShortURL: shorted(testCode),
	}, got)
	s.Require().Equal(testLongURL, s.svc.longURL)
}

func (s *URLHandlerSuite) TestCreateRejectsBadJSON() {
	body := `{"url"`
	c, rec := s.postJSON(body)
	// Error returning from create fun in handler is not a http error
	s.Require().NoError(s.h.Create(c))
	s.Require().Equal(http.StatusBadRequest, rec.Code)
	s.Require().Equal("invalid JSON", s.decodeError(rec).Data.Message)
	s.Require().Empty(s.svc.longURL)
}

func (s *URLHandlerSuite) TestCreateMapsServiceErrors() {
	cases := []struct {
		name    string
		err     error
		status  int
		message string
	}{
		{"invalid url", service.ErrInvalidURL, http.StatusBadRequest, "Invalid URL"},
		{"code generation", service.ErrCodeGeneration, http.StatusServiceUnavailable, "unavailable"},
		{"not found", repository.ErrNotFound, http.StatusNotFound, "Not found"},
		{"unknown", errors.New("connection reset"), http.StatusInternalServerError, "internal server error"},
	}
	for _, tc := range cases {
		s.Run(tc.name, func() {
			s.SetupTest()
			s.svc.shortenErr = tc.err

			c, rec := s.postJSON(fmt.Sprintf(`{"url":%q}`, testLongURL))
			s.Require().NoError(s.h.Create(c))
			s.Require().Equal(tc.status, rec.Code)

			body := s.decodeError(rec)
			s.Require().Equal(tc.status, body.Status)
			s.Require().Equal(tc.message, body.Data.Message)
		})
	}
}

func (s *URLHandlerSuite) TestCreateMapsWrappedSentinel() {
	s.svc.shortenErr = fmt.Errorf("%w: %w", service.ErrCodeGeneration, errors.New("random source failed"))
	c, rec := s.postJSON(fmt.Sprintf(`{"url":%q}`, testLongURL))

	s.Require().NoError(s.h.Create(c))

	s.Require().Equal(http.StatusServiceUnavailable, rec.Code)
}

func (s *URLHandlerSuite) TestRedirectSucceeds() {
	c, rec := s.getCode(testCode)
	s.Require().NoError(s.h.Redirect(c))
	s.Require().Equal(http.StatusFound, rec.Code)
	s.Require().Equal(testLongURL, rec.Header().Get(echo.HeaderLocation))
	s.Require().Equal(testCode, s.svc.code)
}

func (s *URLHandlerSuite) TestRedirectFailsCodeUnknown() {
	s.svc.resolveErr = repository.ErrNotFound
	c, rec := s.getCode("SOMETH")
	s.Require().NoError(s.h.Redirect(c))
	s.Require().Equal(http.StatusNotFound, rec.Code)
	s.Require().Equal("Not found", s.decodeError(rec).Data.Message)
	s.Require().Empty(rec.Header().Get(echo.HeaderLocation))
}

func (s *URLHandlerSuite) TestRedirectUnknownError() {
	s.svc.resolveErr = errors.New("connection error")
	c, rec := s.getCode(testCode)
	s.Require().NoError(s.h.Redirect(c))
	s.Require().Equal(http.StatusInternalServerError, rec.Code)
}

// --------------- Error builder -------------

func (s *URLHandlerSuite) TestErrorBuilderMirrorsMessageIntoData() {
	c, rec := s.postJSON(`{}`)

	s.Require().NoError(errorBuilder(c, http.StatusTeapot, errorData{Message: "only message"}))

	body := s.decodeError(rec)
	s.Require().Equal("only message", body.Data.Message)
	s.Require().Equal("only message", body.Data.Data)
}

func (s *URLHandlerSuite) TestErrorBuilderMirrorsDataIntoMessage() {
	c, rec := s.postJSON(`{}`)

	s.Require().NoError(errorBuilder(c, http.StatusTeapot, errorData{Data: "only data"}))

	body := s.decodeError(rec)
	s.Require().Equal("only data", body.Data.Message)
	s.Require().Equal("only data", body.Data.Data)
}

func (s *URLHandlerSuite) TestErrorBuilderFallsBackToUnknown() {
	c, rec := s.postJSON(`{}`)

	s.Require().NoError(errorBuilder(c, http.StatusInternalServerError, errorData{}))

	body := s.decodeError(rec)
	s.Require().Equal("unknown message", body.Data.Message)
	s.Require().Equal("unknown message", body.Data.Data)
}
