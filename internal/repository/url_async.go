package repository

import (
	"context"
	"sync"

	"github.com/sirupsen/logrus"
	"onboarding.snapp.tech/onboarding/internal/config"
	"onboarding.snapp.tech/onboarding/internal/model"
)

type AsyncURLRepo struct {
	next     URLRepository
	jobs     chan model.URLModel
	wg       sync.WaitGroup
	workers  int
	stopOnce sync.Once
	context  context.Context
}

var _ URLRepository = (*AsyncURLRepo)(nil)

// Creates an async url repo conformed to URLRepositry interface, using next repo and async config
func NewAsyncURLRepo(next URLRepository, cfg config.AsyncConfig) *AsyncURLRepo {
	return &AsyncURLRepo{next: next,
		jobs:    make(chan model.URLModel, cfg.QueueSize),
		workers: cfg.Workers,
		context: context.Background(),
	}
}

// Creates a worker func that iterates through jobs in jobs channel and performs save per job
// When all jobs are done, sends done signal to repo's wait group
func (r *AsyncURLRepo) Worker() {
	defer r.wg.Done()
	for u := range r.jobs {
		if err := r.next.Save(r.context, u); err != nil {
			logrus.WithError(err).WithField("code", u.Code).Error("async job failed")
		}
	}
}

// Starts worker pool, creates one goroutine per worker and increments repo's wait group number
func (r *AsyncURLRepo) Start() {
	for range r.workers {
		// per job, wee increment counter of work group
		r.wg.Add(1)
		go r.Worker()
	}
}

func (r *AsyncURLRepo) Stop(ctx context.Context) error {
	// Close needs to be called exactly once, any more would cause panic
	// Also we couldn't use bool flag becase two goroutines might reach this and both receive false and perform close and cause panic too
	r.stopOnce.Do(func() {
		close(r.jobs)
	})
	// We create this chan to observe (select) whether wg is done. Sice wg is not chan itself, we create this chan to use select to also observe ctx
	done := make(chan struct{})
	go func() {
		// Waits on work group until it reaches zero
		// This has to be in a separate goroutine to avoid blocking Stop func so that select could be able to observe ctx.Done too
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}

}

func (r *AsyncURLRepo) Save(ctx context.Context, u model.URLModel) error {
	r.jobs <- u
	return nil
}

func (r *AsyncURLRepo) GetByCode(ctx context.Context, code string) (model.URLModel, error) {
	return r.next.GetByCode(ctx, code)
}
