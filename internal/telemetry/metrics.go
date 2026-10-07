package telemetry

import (
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type Metrics struct {
	requestDuration *prometheus.HistogramVec
	requestsTotal   *prometheus.CounterVec
	cacheOps        *prometheus.CounterVec
	queueDepth      prometheus.Gauge
	asyncInserts    *prometheus.CounterVec
}

func New(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		requestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "http_request_duration_sec",
			Help:    "http req latency in secods",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5},
		}, []string{"route", "method", "status"}),
		requestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "http_requests_total",
			Help: "Total HTTP requests handled.",
		}, []string{"route", "method", "status"}),

		cacheOps: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "cache_operations_total",
			Help: "Cache operations by outcome.",
		}, []string{"op", "result"}),

		queueDepth: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "async_queue_depth",
			Help: "Jobs currently waiting in the async write queue.",
		}),

		asyncInserts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "async_inserts_total",
			Help: "Async durable inserts by outcome.",
		}, []string{"result"}),
	}

	reg.MustRegister(
		m.requestDuration,
		m.requestsTotal,
		m.cacheOps,
		m.queueDepth,
		m.asyncInserts,
	)
	return m
}

func (m *Metrics) ObserveRequest(route, method string, status int, d time.Duration) {
	code := strconv.Itoa(status)
	m.requestDuration.WithLabelValues(route, method, code).Observe(d.Seconds())
	m.requestsTotal.WithLabelValues(route, method, code).Inc()
}

func (m *Metrics) RecordCacheOps(op, result string) {
	m.cacheOps.WithLabelValues(op, result).Inc()
}

func (m *Metrics) SetQueueDepth(n int) {
	m.queueDepth.Set(float64(n))
}

func (m *Metrics) RecordAsyncInsert(result string) {
	m.asyncInserts.WithLabelValues(result).Inc()
}

func (m *Metrics) RequestsTotalFor(route, method, status string) prometheus.Counter {
	return m.requestsTotal.WithLabelValues(route, method, status)
}

func (m *Metrics) RequestsTotalVec() *prometheus.CounterVec { return m.requestsTotal }

func (m *Metrics) CacheOpsFor(op, result string) prometheus.Counter {
	return m.cacheOps.WithLabelValues(op, result)
}

func (m *Metrics) QueueDepthGauge() prometheus.Gauge { return m.queueDepth }

func (m *Metrics) AsyncInsertsFor(result string) prometheus.Counter {
	return m.asyncInserts.WithLabelValues(result)
}
