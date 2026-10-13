package cache

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/sirupsen/logrus"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/config"
)

func Open(ctx context.Context, cfg config.CacheConfig) (*redis.Client, error) {
	addr := fmt.Sprintf("%s:%d", cfg.Addr, cfg.Port)
	rds := redis.NewClient(&redis.Options{
		Addr:     addr,
		Password: cfg.Password,
		DB:       cfg.DB,
	})
	pingCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.PingTimeout)*time.Second)
	defer cancel()
	if err := rds.Ping(pingCtx).Err(); err != nil {
		if closeErr := rds.Close(); closeErr != nil {
			logrus.WithError(errors.Join(err, closeErr)).Error("error closing redis connection while pinging")
			return nil, errors.Join(err, closeErr)
		}
		logrus.WithError(err).Error("error pinging redis")
		return nil, fmt.Errorf("error pinging redis %w", err)
	}
	return rds, nil
}

func Close(c *redis.Client) {
	if err := c.Close(); err != nil {
		logrus.WithError(err).Error("close cache err")
	}
}
