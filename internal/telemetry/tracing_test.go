package telemetry

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/config"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

type TracingSuite struct {
	suite.Suite
	cfg config.TelemetryConfig
}

func TestTracingSuite(t *testing.T) {
	suite.Run(t, new(TracingSuite))
}

func (s *TracingSuite) SetupTest() {
	s.cfg = config.TelemetryConfig{
		Enabled:     true,
		Endpoint:    "localhost:4317",
		ServiceName: "test-service",
		SampleRatio: 1.0,
	}
}

// shutdown flushes with a bounded context.
//
// Shutdown drains the batch processor, and these tests export to a collector
// that is not running, so an unbounded context waits out the exporter's 10s
// default timeout — once per test that created a span. serve.go has the same
// hazard and avoids it the same way, by passing the bounded shutdownCtx.
func (s *TracingSuite) shutdown(tp *sdktrace.TracerProvider) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_ = tp.Shutdown(ctx)
}

func (s *TracingSuite) TestDisabledReturnsUsableProvider() {
	s.cfg.Enabled = false

	tp, err := NewTracerProvider(context.Background(), s.cfg)

	s.Require().NoError(err)
	s.Require().NotNil(tp)

	_, span := tp.Tracer("test").Start(context.Background(), "op")
	s.NotPanics(func() { span.End() })

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	s.Require().NoError(tp.Shutdown(ctx))
}

func (s *TracingSuite) TestDisabledProducesNonRecordingSpans() {
	s.cfg.Enabled = false
	tp, err := NewTracerProvider(context.Background(), s.cfg)
	s.Require().NoError(err)
	defer s.shutdown(tp)

	_, span := tp.Tracer("test").Start(context.Background(), "op")
	defer span.End()

	s.False(span.IsRecording(), "a disabled provider must not record")
}

func (s *TracingSuite) TestEnabledProducesRecordingSpans() {
	tp, err := NewTracerProvider(context.Background(), s.cfg)
	s.Require().NoError(err)
	defer s.shutdown(tp)

	_, span := tp.Tracer("test").Start(context.Background(), "op")
	defer span.End()

	s.True(span.IsRecording(), "sample_ratio 1.0 must record")
	s.True(span.SpanContext().IsValid())
}

func (s *TracingSuite) TestUnreachableCollectorDoesNotFailStartup() {
	s.cfg.Endpoint = "127.0.0.1:1"

	tp, err := NewTracerProvider(context.Background(), s.cfg)

	s.Require().NoError(err)
	s.Require().NotNil(tp)

	_, span := tp.Tracer("test").Start(context.Background(), "op")
	s.NotPanics(func() { span.End() })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s.NotPanics(func() { _ = tp.Shutdown(ctx) })
}

func (s *TracingSuite) TestShutdownIsIdempotent() {
	tp, err := NewTracerProvider(context.Background(), s.cfg)
	s.Require().NoError(err)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	s.Require().NoError(tp.Shutdown(ctx))
	s.NotPanics(func() { _ = tp.Shutdown(ctx) })
}

func (s *TracingSuite) TestPropagatorEmitsW3CTraceparent() {
	tp, err := NewTracerProvider(context.Background(), s.cfg)
	s.Require().NoError(err)
	defer s.shutdown(tp)

	ctx, span := tp.Tracer("test").Start(context.Background(), "op")
	defer span.End()

	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)

	s.Contains(carrier, "traceparent")
	s.Contains(carrier["traceparent"], span.SpanContext().TraceID().String())
}

func (s *TracingSuite) TestTracerUsesGlobalProvider() {
	tp, err := NewTracerProvider(context.Background(), s.cfg)
	s.Require().NoError(err)
	defer s.shutdown(tp)

	_, span := Tracer().Start(context.Background(), "op")
	defer span.End()

	s.True(span.IsRecording(), "package-level Tracer must resolve to the registered provider")
}
