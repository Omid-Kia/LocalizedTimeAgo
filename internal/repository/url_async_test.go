package repository

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	"onboarding.snapp.tech/onboarding/internal/config"
	"onboarding.snapp.tech/onboarding/internal/model"
)

type asyncNextRepo struct {
	mu      sync.Mutex
	saved   []model.URLModel
	ctxErrs []error
	saveErr error
	entered chan struct{}
	blocked chan struct{}
	url     model.URLModel
	getErr  error
}

func (r *asyncNextRepo) Save(ctx context.Context, u model.URLModel) error {
	if r.entered != nil {
		r.entered <- struct{}{}
	}
	if r.blocked != nil {
		<-r.blocked
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.saved = append(r.saved, u)
	r.ctxErrs = append(r.ctxErrs, ctx.Err())
	return r.saveErr
}

func (r *asyncNextRepo) GetByCode(ctx context.Context, code string) (model.URLModel, error) {
	if r.getErr != nil {
		return model.URLModel{}, r.getErr
	}
	return r.url, nil
}

func (r *asyncNextRepo) savedCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.saved)
}

type URLAsyncSuite struct {
	suite.Suite
	next *asyncNextRepo
	now  time.Time
}

func (s *URLAsyncSuite) SetupTest() {
	s.now = time.Date(2026, 9, 23, 13, 10, 0, 0, time.UTC)
	s.next = &asyncNextRepo{url: s.mockModel()}

}

func (s *URLAsyncSuite) mockModel() model.URLModel {
	return model.URLModel{
		Code:      "ABCDEF",
		LongURL:   "https://snapp.ir",
		CreatedAt: s.now,
	}
}

func (s *URLAsyncSuite) newPool(workers, queue int) *AsyncURLRepo {
	return NewAsyncURLRepo(s.next, config.AsyncConfig{
		Enabled:   true,
		Workers:   workers,
		QueueSize: queue,
	})
}
func TestURLAsyncSuite(t *testing.T) {
	suite.Run(t, new(URLAsyncSuite))
}

func (s *URLAsyncSuite) TestSaveDoesNotCallNext() {
	p := s.newPool(1, 4)
	err := p.Save(context.Background(), s.mockModel())
	s.Require().NoError(err)
	s.Require().Equal(0, s.next.savedCount())
}
