package repository

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/sirupsen/logrus"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/config"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/model"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/telemetry"
	"go.opentelemetry.io/otel/attribute"
)

type RedisURLRepo struct {
	next   URLRepository
	client redis.Cmdable
	cfg    config.CacheConfig
	m      CacheMetrics
}

const cacheKeyPrefix = "url:"

var _ (URLRepository) = (*RedisURLRepo)(nil)

func NewRedisURLRepo(next URLRepository, client redis.Cmdable, cfg config.CacheConfig, m CacheMetrics) *RedisURLRepo {
	if m == nil {
		m = nilCacheMetric{}
	}
	return &RedisURLRepo{
		next:   next,
		client: client,
		cfg:    cfg,
		m:      m,
	}
}

func (r *RedisURLRepo) Save(ctx context.Context, u model.URLModel) error {
	ctx, span := telemetry.Tracer().Start(ctx, "redis.Save")
	defer span.End()
	if err := r.next.Save(ctx, u); err != nil {
		span.RecordError(err)
		return err
	}
	r.set(ctx, u)
	return nil
}

func (r *RedisURLRepo) GetByCode(ctx context.Context, code string) (model.URLModel, error) {
	ctx, span := telemetry.Tracer().Start(ctx, "redis.GetByCode")
	defer span.End()

	key := keyed(code)
	raw, err := r.client.Get(ctx, key).Bytes()
	switch {
	case err == nil:
		var url model.URLModel
		if uErr := json.Unmarshal(raw, &url); uErr == nil {
			span.SetAttributes(attribute.String("cache.result", "hit"))
			r.m.RecordCacheOps("get", "hit")
			return url, nil
		} else {
			span.SetAttributes(attribute.String("cache.result", "error"))
			r.m.RecordCacheOps("get", "error")
			logrus.WithError(uErr).WithField("key", key).Warn("cache: corrupt entry, falling through")
		}
	case errors.Is(err, redis.Nil):
		span.SetAttributes(attribute.String("cache.result", "miss"))
		r.m.RecordCacheOps("get", "miss")
	default:
		span.SetAttributes(attribute.String("cache.result", "error"))
		r.m.RecordCacheOps("get", "error")
		logrus.WithError(err).WithField("key", key).Warn("cache: get failed, falling through")
	}
	u, err := r.next.GetByCode(ctx, code)
	if err != nil {
		return model.URLModel{}, err
	}
	r.set(ctx, u)
	return u, nil
}

func keyed(code string) string {
	return cacheKeyPrefix + code
}

func (r *RedisURLRepo) set(ctx context.Context, u model.URLModel) {
	raw, err := json.Marshal(u)
	if err != nil {
		r.m.RecordCacheOps("set", "error")
		logrus.WithError(err).Error("error marshaling url model")
		return
	}
	if err := r.client.Set(ctx, keyed(u.Code), raw, time.Duration(r.cfg.TTL)*time.Second).Err(); err != nil {
		r.m.RecordCacheOps("set", "error")
		logrus.WithError(err).Error("error writing redis")
		return
	}
	r.m.RecordCacheOps("set", "ok")
}
