package repository

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/sirupsen/logrus"
	"onboarding.snapp.tech/onboarding/internal/config"
	"onboarding.snapp.tech/onboarding/internal/model"
)

type RedisURLRepo struct {
	next   URLRepository
	client redis.Cmdable
	cfg    config.CacheConfig
}

const cacheKeyPrefix = "url:"

var _ (URLRepository) = (*RedisURLRepo)(nil)

func NewRedisURLRepo(next URLRepository, client redis.Cmdable, cfg config.CacheConfig) *RedisURLRepo {
	return &RedisURLRepo{
		next:   next,
		client: client,
		cfg:    cfg,
	}
}

func (r *RedisURLRepo) Save(ctx context.Context, u model.URLModel) error {
	// First we save object in other persistant repos
	if err := r.next.Save(ctx, u); err != nil {
		return err
	}
	// Then we save it in cache
	r.set(ctx, u)
	return nil
}

func (r *RedisURLRepo) GetByCode(ctx context.Context, code string) (model.URLModel, error) {
	// First builds the key readable by redis to get object
	key := keyed(code)
	// redis returns raw data as []bytes. It needs to be marshalled as json
	raw, err := r.client.Get(ctx, key).Bytes()
	switch {
	case err == nil:
		var url model.URLModel
		if uErr := json.Unmarshal(raw, &url); uErr == nil {
			return url, nil
		} else {
			logrus.WithError(uErr).WithField("key", key).Warn("cache: corrupt entry, falling through")
		}
	case errors.Is(err, redis.Nil):
		// Miss. Expected on every first read — deliberately not logged.
	default:
		logrus.WithError(err).WithField("key", key).Warn("cache: get failed, falling through")
	}
	// If we get here, it means data with provided key isn't present in cache layer so we try other persistant repositories
	u, err := r.next.GetByCode(ctx, code)
	if err != nil {
		return model.URLModel{}, err
	}
	// After we retreived object from other persistant repos, we save them in redis for future uses
	r.set(ctx, u)
	return u, nil
}

func keyed(code string) string {
	return cacheKeyPrefix + code
}

func (r *RedisURLRepo) set(ctx context.Context, u model.URLModel) {
	raw, err := json.Marshal(u)
	if err != nil {
		logrus.WithError(err).Error("error marshaling url model")
		return
	}
	if err := r.client.Set(ctx, keyed(u.Code), raw, time.Duration(r.cfg.TTL)*time.Second).Err(); err != nil {
		logrus.WithError(err).Error("error writing redis")
	}
}
