package cache

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/joho/godotenv"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/suite"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/config"
)

type CacheSuite struct {
	suite.Suite
	cfg config.CacheConfig
}

// testRedisHost lets CI point the suite at a service container. The GitLab
// Docker executor runs services as separate containers reachable by alias,
// not on the job container's loopback.
func testRedisHost() string {
	if h := os.Getenv("TEST_REDIS_HOST"); h != "" {
		return h
	}
	return "127.0.0.1"
}

func (s *CacheSuite) SetupSuite() {
	_ = godotenv.Load("../../.env")
}
func TestCacheSuite(t *testing.T) {
	suite.Run(t, new(CacheSuite))
}

func (s *CacheSuite) SetupTest() {
	s.cfg = config.CacheConfig{
		Enabled:     true,
		Addr:        testRedisHost(),
		Port:        6379,
		DB:          0,
		TTL:         3600,
		PingTimeout: 1,
	}
}

func (s *CacheSuite) freePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	p := l.Addr().(*net.TCPAddr).Port
	s.Require().NoError(l.Close())
	return p
}

func (s *CacheSuite) cachAvailable() error {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(testRedisHost(), "6379"), time.Second*2)
	if err != nil {
		return err
	}
	_ = conn.Close()
	return nil
}

func (s *CacheSuite) TestOpenFailsWhenNotListening() {
	s.cfg.Port = s.freePort()
	c, err := Open(context.Background(), s.cfg)
	s.Require().Error(err)
	s.Nil(c)
	s.Require().ErrorContains(err, "error pinging redis")
}

func (s *CacheSuite) TestOpenFailsWithWrongPassword() {
	err := s.cachAvailable()
	s.Require().NoError(err)
	s.cfg.Password = "some random passworf"
	c, err := Open(context.Background(), s.cfg)
	s.Require().ErrorContains(err, "WRONGPASS")
	s.Nil(c)

}

func (s *CacheSuite) TestOpenStopsOnContextCancel() {
	s.cfg.Port = s.freePort()
	s.cfg.PingTimeout = 30
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c, err := Open(ctx, s.cfg)
	s.Require().ErrorContains(err, "context canceled")
	s.Require().Nil(c)
}

func (s *CacheSuite) TestOpenSucceds() {
	password := os.Getenv("APP_CACHE_PASSWORD")
	s.NotEmpty(password)
	s.cfg.Password = password
	err := s.cachAvailable()
	s.Require().NoError(err)
	c, err := Open(context.Background(), s.cfg)
	s.Require().NoError(err)
	s.Require().NotNil(c)
	defer Close(c)
	s.Require().NoError(c.Ping(context.Background()).Err())
}

func (s *CacheSuite) TestCloseCache() {
	c := redis.NewClient(&redis.Options{
		Addr: fmt.Sprintf("127.0.0.1:%s", strconv.Itoa(s.freePort())),
	})

	s.NotPanics(func() { Close(c) })
	s.NotPanics(func() { Close(c) })

}
