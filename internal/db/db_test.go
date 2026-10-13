package db

import (
	"context"
	"net"
	"os"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/joho/godotenv"
	"github.com/stretchr/testify/suite"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/config"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type DBSuite struct {
	suite.Suite
	cfg config.DatabaseConfig
}

func TestDBSuite(t *testing.T) {
	suite.Run(t, new(DBSuite))
}

func (s *DBSuite) freePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	port := l.Addr().(*net.TCPAddr).Port
	s.Require().NoError(l.Close())
	return port
}

// testPostgresHost lets CI point the live-Postgres test at a service
// container. The GitLab Docker executor runs services as separate containers
// reachable by alias, not on the job container's loopback.
func testPostgresHost() string {
	if h := os.Getenv("TEST_POSTGRES_HOST"); h != "" {
		return h
	}
	return "127.0.0.1"
}

// SetupSuite loads .env so a bare `go test ./...` can reach the live Postgres
// without the caller sourcing it first. Best-effort: in CI the file is absent,
// APP_DATABASE_PASSWORD stays unset, and TestOpenSucceedsLivePostgres skips.
func (s *DBSuite) SetupSuite() {
	_ = godotenv.Load("../../.env")
}

func (s *DBSuite) SetupTest() {
	s.cfg = config.DatabaseConfig{
		Host: "localhost", Port: 5432, User: "postgres", Name: "shortener",
		SSLMode: "disable", Password: "secret",
		MaxOpenConns: 25, MaxIdleConns: 5, ConnMaxLifetime: 300, PingTimeout: 1,
	}
}

func (s *DBSuite) TestReplaceQuoteValues() {
	cases := map[string]string{
		`'localhost'`:   "localhost",
		`'pass word'`:   "pass word",
		`'back\\slash'`: `back\slash`,
		`''`:            "",
		`'pa\'ss'`:      `pa'ss`,
		`'a\\\'b'`:      `a\'b`,
	}
	for k, v := range cases {
		s.Require().Equal(k, replace(v))
	}
}

func (s *DBSuite) TestDSNBuildsSucceeds() {
	dsn := buildDsn(s.cfg)
	s.Require().Equal(`host='localhost' port=5432 user='postgres' password='secret' dbname='shortener' sslmode='disable'`, dsn)
}

func (s *DBSuite) TestDSNBuildEmptyPasswordSuccess() {
	s.cfg.Password = ""
	dsn := buildDsn(s.cfg)
	s.Require().Contains(dsn, `password=''`)
	s.Require().Contains(dsn, `dbname='shortener'`)
}

func (s *DBSuite) TestBuildDsnLeavesPortUnquoted() {
	s.cfg.Port = 6543
	s.Require().Contains(buildDsn(s.cfg), "port=6543")
}

func (s *DBSuite) TestBuildDsnQuotesValuesWithSpaces() {
	s.cfg.Password = "some pass"
	s.Require().Contains(buildDsn(s.cfg), `password='some pass'`)
}

func (s *DBSuite) postgresAvailable() bool {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(testPostgresHost(), "5432"), time.Second)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (s *DBSuite) TestOpenFailsWithRandomCode() {
	s.cfg.Port = s.freePort()
	gormDB, err := Open(context.Background(), s.cfg)
	s.Require().Error(err)
	s.Nil(gormDB)
}

func (s *DBSuite) TestOpenStopsWhenContextCancelled() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.cfg.Host = "127.0.0.1"
	s.cfg.Port = s.freePort()
	s.cfg.PingTimeout = 30
	gormDB, err := Open(ctx, s.cfg)
	s.Require().Error(err)
	s.Nil(gormDB)
}

func (s *DBSuite) newMockGorm() *gorm.DB {
	sqlDB, _, err := sqlmock.New()
	s.Require().NoError(err)
	gormDB, err := gorm.Open(postgres.New(postgres.Config{
		Conn: sqlDB, PreferSimpleProtocol: true,
	}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	s.Require().NoError(err)
	return gormDB
}

func (s *DBSuite) TestCloseDoesNotPanic() {
	gormDB := s.newMockGorm()

	s.NotPanics(func() { Close(gormDB) })
	s.NotPanics(func() { Close(gormDB) })
}

func (s *DBSuite) TestOpenSucceedsLivePostgres() {
	password := os.Getenv("APP_DATABASE_PASSWORD")
	if !s.postgresAvailable() || password == "" {
		s.T().Skipf("needs postgres on %s:5432 and APP_DATABASE_PASSWORD", testPostgresHost())
	}
	s.cfg.Password = password
	// Overridden here rather than in SetupTest, because TestDSNBuildsSucceeds
	// asserts the exact DSN string built from the default host.
	s.cfg.Host = testPostgresHost()

	gormDB, err := Open(context.Background(), s.cfg)

	s.Require().NoError(err)
	s.Require().NotNil(gormDB)
	defer Close(gormDB)

	sqlDB, err := gormDB.DB()
	s.Require().NoError(err)
	s.Equal(25, sqlDB.Stats().MaxOpenConnections, "pool config must be applied")
}
