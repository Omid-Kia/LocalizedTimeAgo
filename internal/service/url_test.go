package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	"onboarding.snapp.tech/onboarding/internal/config"
	"onboarding.snapp.tech/onboarding/internal/model"
	"onboarding.snapp.tech/onboarding/internal/repository"
)

const testAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

const testBytes = "\x00\x01\x02\x03\x04\x05"

var errRandomSource = errors.New("random source failed")

type fixedClock struct {
	t time.Time
}

func (f fixedClock) Now() time.Time {
	return f.t
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) {
	return 0, errRandomSource
}

type testRepo struct {
	errs  []error
	calls int
	inner repository.URLRepository
}

func (t *testRepo) Save(ctx context.Context, u model.URLModel) error {
	t.calls++
	if len(t.errs) > 0 {
		err := t.errs[0]
		t.errs = t.errs[1:]
		return err
	}
	return t.inner.Save(ctx, u)
}

func (t *testRepo) GetByCode(ctx context.Context, code string) (model.URLModel, error) {
	return t.inner.GetByCode(ctx, code)
}

type URLServiceSuite struct {
	suite.Suite
	frozen time.Time
	cfg    config.ServiceConfig
}

func (s *URLServiceSuite) SetupTest() {
	s.frozen = time.Date(2026, 11, 14, 12, 0, 0, 0, time.Local)
	s.cfg = config.ServiceConfig{
		Alphabet:    testAlphabet,
		CodeLength:  6,
		MaxAttempts: 5,
	}
}

func (s *URLServiceSuite) newService(repo repository.URLRepository, r io.Reader) *URLService {
	return NewURLService(repo, s.cfg, fixedClock{s.frozen}, r)
}

func TestURLServiceSuite(t *testing.T) {
	suite.Run(t, new(URLServiceSuite))
}

func (s *URLServiceSuite) TestShortenReturnsModel() {
	repo := &testRepo{
		inner: repository.NewURLMemoryRepo(),
	}
	r := strings.NewReader(testBytes)
	svc := s.newService(repo, r)
	got, err := svc.Shorten(context.Background(), "https://snapp.ir")
	expected := model.URLModel{
		Code:      "ABCDEF",
		LongURL:   "https://snapp.ir",
		CreatedAt: s.frozen,
	}
	s.Require().NoError(err)
	s.Equal(expected, got)
}

func (s *URLServiceSuite) TestShortenReturnsTrimmed() {
	repo := &testRepo{
		inner: repository.NewURLMemoryRepo(),
	}
	r := strings.NewReader(testBytes)
	svc := s.newService(repo, r)
	got, err := svc.Shorten(context.Background(), "   https://snapp.ir  ")
	expected := model.URLModel{
		Code:      "ABCDEF",
		LongURL:   "https://snapp.ir",
		CreatedAt: s.frozen,
	}
	s.Require().NoError(err)
	s.Equal(expected, got)
}

func (s *URLServiceSuite) TestShortenReturnsInvalidURL() {
	repo := &testRepo{
		inner: repository.NewURLMemoryRepo(),
	}
	r := strings.NewReader(testBytes)
	svc := s.newService(repo, r)
	cases := []string{"", "  ", "url://some.some", "snapp.ir", "https://"}
	for _, c := range cases {
		_, err := svc.Shorten(context.Background(), c)
		s.ErrorIs(err, ErrInvalidURL)
	}

}

func (s *URLServiceSuite) TestShortenGeneratesDuplicateCode() {
	repo := &testRepo{
		errs:  []error{repository.ErrExists},
		inner: repository.NewURLMemoryRepo(),
	}
	// Two attempts consume two codes, so the reader needs 12 bytes.
	svc := s.newService(repo, strings.NewReader(strings.Repeat(testBytes, 2)))

	got, err := svc.Shorten(context.Background(), "https://snapp.ir")

	s.Require().NoError(err)
	s.Equal(2, repo.calls, "should have retried exactly once")
	s.Equal("ABCDEF", got.Code)
}

// TestShortenGivesUpAfterMaxAttempts covers the exit after the retry loop:
// every attempt collides, so Shorten runs out of attempts and returns
// ErrCodeGeneration. This is the path the handler maps to 503.
//
// Five queued ErrExists means every Save collides. The reader needs 30 bytes
// because each of the 5 attempts calls generateCode, which consumes 6.
//
// Asserting calls == MaxAttempts pins the loop bound: an off-by-one would
// otherwise pass unnoticed.
func (s *URLServiceSuite) TestShortenGivesUpAfterMaxAttempts() {
	repo := &testRepo{
		errs: []error{
			repository.ErrExists, repository.ErrExists, repository.ErrExists,
			repository.ErrExists, repository.ErrExists,
		},
		inner: repository.NewURLMemoryRepo(),
	}
	svc := s.newService(repo, strings.NewReader(strings.Repeat(testBytes, 5)))

	_, err := svc.Shorten(context.Background(), "https://snapp.ir")

	s.ErrorIs(err, ErrCodeGeneration)
	s.Equal(s.cfg.MaxAttempts, repo.calls)
}

func (s *URLServiceSuite) TestShortenCodeGenerateError() {
	repo := &testRepo{inner: repository.NewURLMemoryRepo()}
	svc := s.newService(repo, failingReader{})
	_, err := svc.Shorten(context.Background(), "https://snapp.ir")
	s.Require().ErrorIs(err, errRandomSource)
	s.ErrorContains(err, "error generating code")
}

// TestShortenWithZeroMaxAttempts covers the case where the retry loop body is
// never entered. Config validation forbids MaxAttempts <= 0 in production, but
// the service must still fail safely rather than return a zero model with a nil
// error. Setting s.cfg here is safe because SetupTest rebuilds it per test.
func (s *URLServiceSuite) TestShortenWithZeroMaxAttempts() {
	s.cfg.MaxAttempts = 0
	repo := &testRepo{inner: repository.NewURLMemoryRepo()}
	svc := s.newService(repo, strings.NewReader(testBytes))

	_, err := svc.Shorten(context.Background(), "https://snapp.ir")

	s.ErrorIs(err, ErrCodeGeneration)
	s.Zero(repo.calls, "loop body must not run")
}

// TestShortenPropagatesRepoError covers the `case err != nil` branch: an error
// that is NOT a collision must be returned immediately, unchanged, without
// retrying.
//
// calls == 1 is the assertion that matters. If the switch is ever rewritten so
// any error continues the loop, a dead database would burn all five attempts
// and surface as ErrCodeGeneration — wrong error, five times the load on
// something already failing.
func (s *URLServiceSuite) TestShortenPropagatesRepoError() {
	boom := errors.New("connection reset")
	repo := &testRepo{errs: []error{boom}, inner: repository.NewURLMemoryRepo()}
	svc := s.newService(repo, strings.NewReader(testBytes))

	_, err := svc.Shorten(context.Background(), "https://snapp.ir")

	s.ErrorIs(err, boom)
	s.Equal(1, repo.calls, "a non-collision error must not retry")
}

func (s *URLServiceSuite) TestResolveReturnsURL() {
	repo := &testRepo{inner: repository.NewURLMemoryRepo()}
	svc := s.newService(repo, strings.NewReader(testBytes))
	saved, err := svc.Shorten(context.Background(), "https://snapp.ir")
	s.Require().NoError(err)
	got, err := svc.Resolve(context.Background(), saved.Code)
	s.Require().NoError(err)
	s.Require().Equal(saved, got)
}

func (s *URLServiceSuite) TestResolveRejectsEmptyCode() {
	repo := &testRepo{inner: repository.NewURLMemoryRepo()}
	svc := s.newService(repo, strings.NewReader(testBytes))
	cases := []string{"", " "}
	for _, c := range cases {
		_, err := svc.Resolve(context.Background(), c)
		s.Require().ErrorIs(err, repository.ErrNotFound)
	}

}

func (s *URLServiceSuite) TestResolveNotFoundCode() {
	repo := &testRepo{inner: repository.NewURLMemoryRepo()}
	svc := s.newService(repo, strings.NewReader(testBytes))
	_, err := svc.Resolve(context.Background(), "random")
	s.Require().ErrorIs(err, repository.ErrNotFound)
}

func (s *URLServiceSuite) TestSystemClockReturnsCurrentTime() {
	before := time.Now()
	got := SystemClock().Now()
	after := time.Now()

	s.False(got.Before(before))
	s.False(got.After(after))
}
