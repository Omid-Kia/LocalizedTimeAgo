package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"onboarding.snapp.tech/onboarding/internal/config"
)

// This function creates dsn from separated values stored in config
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

// This func wraps a DSN value in single quotes and escapes any quote or backslash
// inside it.
//
// libpq skips whitespace after '=' before reading a value, so an unquoted empty
// password makes it swallow the NEXT key/value pair instead:
//
//	password= dbname=shortener   →  password becomes "dbname=shortener",
//	                                dbname is never set at all
//
// An empty password is legitimate (local trust authentication), and validate()
// deliberately allows it — so this is a state the config permits and the DSN
// must survive. Values containing spaces break the same way.
//
// Backslashes are escaped before quotes, otherwise the backslashes inserted for
// the quotes would themselves be escaped a second time.
func replace(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `\'`)
	return `'` + s + `'`
}

// This function first
func Open(ctx context.Context, cfg config.DatabaseConfig) (*gorm.DB, error) {
	// First using gorm's postgres driver, we create a postgres gorm dialector which is responsible for translating gorm dialect into postgres's
	// Then we open a gorm db connection on top of that dialector
	gormDB, err := gorm.Open(postgres.Open(buildDsn(cfg)), &gorm.Config{TranslateError: true})
	if err != nil {
		return nil, fmt.Errorf("error dsn %w", err)
	}
	// Since gorm is a layer on top of sql, we need it's pool to add configurations to it
	sqlDB, err := gormDB.DB()
	if err != nil {
		return nil, fmt.Errorf("error sql db %w", err)
	}
	sqlDB.SetMaxIdleConns(cfg.MaxIdleConns)
	sqlDB.SetConnMaxLifetime(time.Duration(cfg.ConnMaxLifetime) * time.Second)
	sqlDB.SetMaxOpenConns(cfg.MaxOpenConns)

	// Gets context from uperhand
	dbCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.PingTimeout)*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(dbCtx); err != nil {
		if dbcloseErr := sqlDB.Close(); dbcloseErr != nil {
			return nil, errors.Join(err, dbcloseErr)
		}
		return nil, fmt.Errorf("error %w", err)
	}
	return gormDB, nil
}

func Close(db *gorm.DB) {
	// retreives the database
	gormDB, err := db.DB()
	if err != nil {
		logrus.WithError(err).Error("error retreiving db while trying to close")
		return
	}
	// Closes connection to database
	if err := gormDB.Close(); err != nil {
		logrus.WithError(err).Error("error closing db")
	}
}
