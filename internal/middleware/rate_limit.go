package middleware

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	echomw "github.com/labstack/echo/v4/middleware"
	"github.com/redis/go-redis/v9"
	"github.com/sirupsen/logrus"
	"golang.org/x/time/rate"
)

const redisLimiterTimeout = 50 * time.Millisecond

type HybridLimiter struct {
	r        redis.Cmdable
	limit    int64
	window   time.Duration
	fallback echomw.RateLimiterStore
	now      func() time.Time
}

var _ echomw.RateLimiterStore = (*HybridLimiter)(nil)

func NewHybridLimiter(r redis.Cmdable, limit int64, window time.Duration, fallback echomw.RateLimiterStore) *HybridLimiter {
	return &HybridLimiter{
		r:        r,
		limit:    limit,
		window:   window,
		fallback: fallback,
		now:      time.Now,
	}
}

func (l *HybridLimiter) Allow(id string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), redisLimiterTimeout)
	defer cancel()
	bucket := l.now().Unix() / int64(l.window.Seconds())
	key := fmt.Sprintf("ratelimit:create:%s:%d", id, bucket)
	pipe := l.r.TxPipeline()
	incr := pipe.Incr(ctx, key)
	pipe.Expire(ctx, key, l.window)
	if _, err := pipe.Exec(ctx); err != nil {
		logrus.WithError(err).Warn("rate limit: redis unavailable, using local limiter")
		return l.fallback.Allow(id)
	}
	return incr.Val() <= l.limit, nil
}

func NewMemoryLimiter(perMinute, burst int) *echomw.RateLimiterMemoryStore {
	return echomw.NewRateLimiterMemoryStoreWithConfig(echomw.RateLimiterMemoryStoreConfig{
		Rate:      rate.Limit(float64(perMinute) / 60),
		Burst:     burst,
		ExpiresIn: 3 * time.Minute,
	})
}

func RateLimit(store echomw.RateLimiterStore) echo.MiddlewareFunc {
	return echomw.RateLimiterWithConfig(echomw.RateLimiterConfig{
		Store: store,
		IdentifierExtractor: func(c echo.Context) (string, error) {
			return c.RealIP(), nil
		},
		DenyHandler: func(c echo.Context, _ string, _ error) error {
			return c.JSON(http.StatusTooManyRequests, map[string]any{
				"status": http.StatusTooManyRequests,
				"data":   map[string]string{"data": "Too many requests", "message": "Too many requests"},
			})
		},
	})
}
