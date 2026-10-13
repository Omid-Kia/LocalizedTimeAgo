package repository

import (
	"context"
	"errors"
	"sync"

	"github.com/sirupsen/logrus"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/config"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/model"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

type job struct {
	url  model.URLModel
	span trace.SpanContext
}
type AsyncURLRepo struct {
	next     URLRepository
	jobs     chan job
	wg       sync.WaitGroup
	workers  int
	stopOnce sync.Once
	context  context.Context
	m        AsyncMetrics
}

var _ URLRepository = (*AsyncURLRepo)(nil)

func NewAsyncURLRepo(next URLRepository, cfg config.AsyncConfig, m AsyncMetrics) *AsyncURLRepo {
	if m == nil {
		m = nilAsyncMetric{}
	}
	return &AsyncURLRepo{next: next,
		jobs:    make(chan job, cfg.QueueSize),
		workers: cfg.Workers,
		context: context.Background(),
		m:       m,
	}
}

func (r *AsyncURLRepo) Worker() {
	defer r.wg.Done()
	for j := range r.jobs {
		r.insert(j)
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
		r.m.SetQueueDepth(0)
		return nil
	case <-ctx.Done():
		r.m.SetQueueDepth(len(r.jobs))
		return ctx.Err()
	}

}

func (r *AsyncURLRepo) insert(j job) {
	ctx, span := telemetry.Tracer().Start(r.context, "async.insert",
		trace.WithLinks(trace.Link{SpanContext: j.span}),
		trace.WithSpanKind(trace.SpanKindConsumer))
	defer span.End()
	r.m.SetQueueDepth(len(r.jobs))
	err := r.next.Save(ctx, j.url)
	switch {
	case err == nil:
		r.m.RecordAsyncInsert("ok")
	case errors.Is(err, ErrExists):
		span.SetAttributes(attribute.String("async.result", "exists"))
		r.m.RecordAsyncInsert("exists")
	default:
		span.RecordError(err)
		r.m.RecordAsyncInsert("error")
		logrus.WithError(err).WithField("code", j.url.Code).Error("async job failed")
	}

}
func (r *AsyncURLRepo) Save(ctx context.Context, u model.URLModel) error {
	r.jobs <- job{
		url:  u,
		span: trace.SpanContextFromContext(ctx),
	}
	r.m.SetQueueDepth(len(r.jobs))
	return nil
}

func (r *AsyncURLRepo) GetByCode(ctx context.Context, code string) (model.URLModel, error) {
	return r.next.GetByCode(ctx, code)
}
