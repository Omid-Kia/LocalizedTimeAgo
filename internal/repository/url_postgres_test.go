package repository

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/suite"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/model"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type URLPostgresSuite struct {
	suite.Suite
	sqlDB *sql.DB
	mock  sqlmock.Sqlmock
	repo  *URLPostgresRepo
	now   time.Time
}

func TestURLPostgresSuite(t *testing.T) {
	suite.Run(t, new(URLPostgresSuite))
}

func (s *URLPostgresSuite) SetupTest() {
	sqlDB, sqlMock, err := sqlmock.New()
	s.Require().NoError(err)
	s.sqlDB = sqlDB
	s.mock = sqlMock
	s.now = time.Date(2026, 9, 15, 12, 0, 0, 0, time.Local)

	gormDb, err := gorm.Open(postgres.New(postgres.Config{
		Conn:                 sqlDB,
		PreferSimpleProtocol: true,
	}), &gorm.Config{
		TranslateError: true,
		Logger:         logger.Default.LogMode(logger.Silent),
	})
	s.Require().NoError(err)
	s.repo = NewURLRepo(gormDb)
}

func (s *URLPostgresSuite) TearDownTest() {
	s.NoError(s.mock.ExpectationsWereMet())
	_ = s.sqlDB.Close()
}

func (s *URLPostgresSuite) getMockModel() model.URLModel {
	return model.URLModel{
		Code:      "ABCDEF",
		LongURL:   "https://snapp.ir",
		CreatedAt: s.now,
	}
}

func (s *URLPostgresSuite) TestSaveInsertsRow() {
	s.mock.ExpectBegin()
	s.mock.ExpectExec(`INSERT INTO "urls" \("code","long_url","created_at"\) VALUES \(\$1,\$2,\$3\)`).
		WithArgs("ABCDEF", "https://snapp.ir", s.now).
		WillReturnResult(sqlmock.NewResult(0, 1))
	s.mock.ExpectCommit()
	err := s.repo.Save(context.Background(), s.getMockModel())
	s.Require().NoError(err)
}

func (s *URLPostgresSuite) TestSaveDuplicateError() {
	s.mock.ExpectBegin()
	s.mock.ExpectExec(`INSERT INTO "urls"`).
		WillReturnError(&pgconn.PgError{Code: "23505", Message: "duplicate key"})
	s.mock.ExpectRollback()

	err := s.repo.Save(context.Background(), s.getMockModel())
	s.Require().Error(err, ErrExists)
}

func (s *URLPostgresSuite) TestSaveConnError() {
	connErr := errors.New("connection error")
	s.mock.ExpectBegin()
	s.mock.ExpectExec(`INSERT INTO "urls"`).
		WillReturnError(connErr)
	s.mock.ExpectRollback()

	err := s.repo.Save(context.Background(), s.getMockModel())
	s.Require().NotErrorIs(err, ErrExists)
	s.Require().NotErrorIs(err, ErrNotFound)
	s.Require().Error(err, connErr)
}

func (s *URLPostgresSuite) TestGetByCodeReturnsOK() {
	sqlMockRows := sqlmock.NewRows([]string{"code", "long_url", "created_at"}).
		AddRow("ABCDEF", "https://snapp.ir", s.now)
	s.mock.ExpectQuery(`SELECT \* FROM "urls" WHERE code = \$1 ORDER BY "urls"."code" LIMIT \$2`).
		WithArgs("ABCDEF", 1).
		WillReturnRows(sqlMockRows)
	got, err := s.repo.GetByCode(context.Background(), "ABCDEF")
	s.Require().NoError(err)
	s.Equal(s.getMockModel(), got)
}

func (s *URLPostgresSuite) TestGetByCodeErrNotFound() {
	s.mock.ExpectQuery(`SELECT \* FROM "urls"`).
		WithArgs("someso", 1).
		WillReturnError(gorm.ErrRecordNotFound)
	_, err := s.repo.GetByCode(context.Background(), "someso")
	s.Require().ErrorIs(err, ErrNotFound)
}

func (s *URLPostgresSuite) TestGetByCodeReturnOtherErr() {
	connErr := errors.New("connection error")
	s.mock.ExpectQuery(`SELECT \* FROM "urls"`).
		WithArgs("someso", 1).
		WillReturnError(connErr)
	_, err := s.repo.GetByCode(context.Background(), "someso")
	s.Require().ErrorIs(err, connErr)
	s.NotErrorIs(err, ErrNotFound)
	s.NotErrorIs(err, ErrExists)
}
