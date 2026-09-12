package repository

import (
	"context"
	"encoding/json"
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
	if err := r.set(ctx, u); err != nil {
		return err
	}
	return nil
}

func (r *RedisURLRepo) GetByCode(ctx context.Context, code string) (model.URLModel, error) {
	// First builds the key readable by redis to get object
	key := keyed(code)
	// redis returns raw data as []bytes. It needs to be marshalled as json
	raw, err := r.client.Get(ctx, key).Bytes()
	if err == nil {
		// We allocate a url object but with no value
		var url model.URLModel
		// We unmarshal raw data returned from redis and fill object with it and then return it
		// If this returned error, it means raw data retreived from redis couldn't be parsed as json
		if err := json.Unmarshal(raw, &url); err != nil {
			logrus.WithError(err).WithField("key", key).Warn("cache: corrupt entry, falling through")
		}
		return url, nil
	}
	// If we get here, it means data with provided key isn't present in cache layer so we try other persistant repositories
	u, err := r.next.GetByCode(ctx, code)
	if err != nil {
		return model.URLModel{}, err
	}
	// After we retreived object from other persistant repos, we save them in redis for future uses
	if err := r.set(ctx, u); err != nil {
		logrus.WithError(err).Error("couldn't write on cache")
	}
	return u, nil
}

func keyed(code string) string {
	return cacheKeyPrefix + code
}

func (r *RedisURLRepo) set(ctx context.Context, u model.URLModel) error {
	raw, err := json.Marshal(u)
	if err != nil {
		logrus.WithError(err).Error("error marshaling url model")
		return err
	}
	if err := r.client.Set(ctx, u.Code, raw, time.Duration(r.cfg.TTL)).Err(); err != nil {
		logrus.WithError(err).Error("error writing redis")
		return err
	}
	return nil
}
