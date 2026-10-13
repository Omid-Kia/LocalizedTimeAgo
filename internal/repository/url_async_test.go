package repository

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/config"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/model"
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

func (s *URLAsyncSuite) newAsyncRepo(workers, queue int) *AsyncURLRepo {
	return NewAsyncURLRepo(s.next, config.AsyncConfig{
		Enabled:   true,
		Workers:   workers,
		QueueSize: queue,
	}, nil)
}
func TestURLAsyncSuite(t *testing.T) {
	suite.Run(t, new(URLAsyncSuite))
}

func (s *URLAsyncSuite) TestSaveDoesNotCallNext() {
	p := s.newAsyncRepo(1, 4)
	err := p.Save(context.Background(), s.mockModel())
	s.Require().NoError(err)
	s.Require().Equal(0, s.next.savedCount())
}

func (s *URLAsyncSuite) TestWorkerDoesEveryJob() {
	r := s.newAsyncRepo(4, 64)
	r.Start()
	for i := range 20 {
		u := s.mockModel()
		u.Code = string(rune('A'+i)) + "BCDEF"
		s.Require().NoError(r.Save(context.Background(), u))
	}

	s.Require().NoError(r.Stop(context.Background()))
	s.Require().Equal(20, s.next.savedCount())
}

func (s *URLAsyncSuite) TestGetByCodeSuccedes() {
	r := s.newAsyncRepo(1, 4)
	got, err := r.GetByCode(context.Background(), "ABCDEF")
	s.Require().NoError(err)
	s.Require().Equal(s.mockModel(), got)
}

func (s *URLAsyncSuite) TestWorkerIgnoresRequestContext() {
	r := s.newAsyncRepo(1, 4)
	reqCtx, cancel := context.WithCancel(context.Background())
	s.Require().NoError(r.Save(reqCtx, s.mockModel()))
	r.Start()
	cancel()
	s.Require().NoError(r.Stop(context.Background()))
	s.Require().Equal(1, s.next.savedCount())
	s.next.mu.Lock()
	defer s.next.mu.Unlock()
	s.NoError(s.next.ctxErrs[0], "worker must not inherit the request context")
}

// A wedged delegate must not hold shutdown open forever. Stop returns its
// context's error; the in-flight insert is abandoned and the process exits.
func (s *URLAsyncSuite) TestStopRespectsContextDeadline() {
	blocked := make(chan struct{})
	s.next.blocked = blocked
	// Release on the way out so the worker does not outlive the test. Being
	// stuck IS the assertion here, so this only ever fires after it.
	defer close(blocked)

	pool := s.newAsyncRepo(1, 4)
	pool.Start()
	s.Require().NoError(pool.Save(context.Background(), s.mockModel()))

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	s.ErrorIs(pool.Stop(ctx), context.DeadlineExceeded)
}

// Shutdown paths can fire twice. A second close(jobs) would panic, so sync.Once
// has to absorb it.
func (s *URLAsyncSuite) TestStopIsIdempotent() {
	pool := s.newAsyncRepo(2, 4)
	pool.Start()
	s.Require().NoError(pool.Save(context.Background(), s.mockModel()))

	s.Require().NoError(pool.Stop(context.Background()))
	s.NotPanics(func() { s.NoError(pool.Stop(context.Background())) })
	s.Equal(1, s.next.savedCount())
}

// One bad insert must not take a worker down, or a single constraint violation
// would permanently shrink the pool.
func (s *URLAsyncSuite) TestWorkerSurvivesDelegateError() {
	s.next.saveErr = ErrExists
	pool := s.newAsyncRepo(1, 8)
	pool.Start()
	for range 3 {
		s.Require().NoError(pool.Save(context.Background(), s.mockModel()))
	}

	s.Require().NoError(pool.Stop(context.Background()))
	s.Equal(3, s.next.savedCount(), "worker must keep draining after an error")
}

// Proves the send blocks rather than dropping — the decision behind using a
// plain `jobs <- u`.
//
// One worker, capacity one: the smallest setup where a third send has nowhere
// to go. Waiting on `entered` guarantees the worker has actually consumed the
// first job before the second is queued, so the buffer state is known rather
// than raced.
//
// The only timing-dependent test here: 50ms to observe blocking, 2s to catch a
// genuine deadlock.
func (s *URLAsyncSuite) TestSaveBlocksWhenQueueFull() {
	blocked := make(chan struct{})
	entered := make(chan struct{}, 4)
	s.next.blocked = blocked
	s.next.entered = entered

	pool := s.newAsyncRepo(1, 1)
	pool.Start()

	s.Require().NoError(pool.Save(context.Background(), s.mockModel()))
	<-entered                                                           // worker is inside Save; the buffer is empty again
	s.Require().NoError(pool.Save(context.Background(), s.mockModel())) // fills the buffer

	// Job 3 has to run in a goroutine: it will block, and blocking the test
	// goroutine would deadlock the test itself.
	done := make(chan struct{})
	go func() {
		_ = pool.Save(context.Background(), s.mockModel())
		close(done)
	}()

	// Inverted assertion: done firing is the FAILURE. Silence is the pass.
	select {
	case <-done:
		s.Fail("Save returned while the queue was full; it must block")
	case <-time.After(50 * time.Millisecond):
	}

	close(blocked)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		s.Fail("Save never unblocked after the queue drained")
	}

	s.Require().NoError(pool.Stop(context.Background()))
	s.Equal(3, s.next.savedCount(), "blocking delays a write, it does not lose it")
}
