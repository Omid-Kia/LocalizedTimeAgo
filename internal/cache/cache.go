package cache

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/sirupsen/logrus"
	"onboarding.snapp.tech/onboarding/internal/config"
)

func Open(ctx context.Context, cfg config.CacheConfig) (*redis.Client, error) {
	redis := redis.NewClient(&redis.Options{
		Addr:     cfg.Addr,
		Password: cfg.Password,
		DB:       cfg.DB,
	})
	pingCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.PingTimeout))
	defer cancel()
	if err := redis.Ping(pingCtx).Err(); err != nil {
		if closeErr := redis.Close(); closeErr != nil {
			return nil, errors.Join(err, closeErr)
		}
		return nil, fmt.Errorf("error pinging redis %w", err)
	}
	return redis, nil
}

func Close(c *redis.Client) {
	if err := c.Close(); err != nil {
		logrus.WithError(err).Error("close cache err")
	}
}
