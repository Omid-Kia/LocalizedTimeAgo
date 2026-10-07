package repository

type CacheMetrics interface {
	RecordCacheOps(op, result string)
}

type nilCacheMetric struct{}

var _ CacheMetrics = (*nilCacheMetric)(nil)

func (nilCacheMetric) RecordCacheOps(op, result string) {}

type AsyncMetrics interface {
	SetQueueDepth(n int)
	RecordAsyncInsert(result string)
}

type nilAsyncMetric struct{}

var _ AsyncMetrics = (*nilAsyncMetric)(nil)

func (nilAsyncMetric) RecordAsyncInsert(result string) {}
func (nilAsyncMetric) SetQueueDepth(n int)             {}
