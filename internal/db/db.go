package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/config"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func buildDsn(cfg config.DatabaseConfig) string {
	return fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=%s sslmode=%s",
		replace(cfg.Host),
		cfg.Port,
		replace(cfg.User),
		replace(cfg.Password),
		replace(cfg.Name),
		replace(cfg.SSLMode),
	)
}

// password= dbname=shortener   →  password becomes "dbname=shortener",
//
//	dbname is never set at all
func replace(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `\'`)
	return `'` + s + `'`
}

func Open(ctx context.Context, cfg config.DatabaseConfig) (*gorm.DB, error) {
	gormDB, err := gorm.Open(postgres.Open(buildDsn(cfg)), &gorm.Config{TranslateError: true})
	if err != nil {
		logrus.WithError(err).Error("error opening db connection using dsn")
		return nil, fmt.Errorf("error dsn %w", err)
	}
	sqlDB, err := gormDB.DB()
	if err != nil {
		logrus.WithError(err).Error("error getting sql db")
		return nil, fmt.Errorf("error sql db %w", err)
	}
	sqlDB.SetMaxIdleConns(cfg.MaxIdleConns)
	sqlDB.SetConnMaxLifetime(time.Duration(cfg.ConnMaxLifetime) * time.Second)
	sqlDB.SetMaxOpenConns(cfg.MaxOpenConns)

	dbCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.PingTimeout)*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(dbCtx); err != nil {
		if dbcloseErr := sqlDB.Close(); dbcloseErr != nil {
			logrus.WithError(errors.Join(err, dbcloseErr)).Error("error pinging db and closing db")
			return nil, errors.Join(err, dbcloseErr)
		}
		logrus.WithError(err).Error("error pinging db. closing")
		return nil, fmt.Errorf("error %w", err)
	}
	return gormDB, nil
}

func Close(db *gorm.DB) {
	gormDB, err := db.DB()
	if err != nil {
		logrus.WithError(err).Error("error retreiving db while trying to close")
		return
	}
	if err := gormDB.Close(); err != nil {
		logrus.WithError(err).Error("error closing db")
	}
}
