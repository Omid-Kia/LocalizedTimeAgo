package config

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type ConfigSuite struct {
	suite.Suite
	cfg Config
}

const testAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

func TestConfigSuite(t *testing.T) {
	suite.Run(t, new(ConfigSuite))
}

func (s *ConfigSuite) SetupTest() {
	s.cfg = Config{
		Server: ServerConfig{
			Port: 8080, BaseURL: "http://localhost:8080", ShutdownTimeout: 10,
			RateLimitConfig: RateLimitConfig{CreatePerMinute: 30, Burst: 10, FallbackPerMinute: 30},
		},
		Version: VersionConfig{API: 1},
		Service: ServiceConfig{Alphabet: testAlphabet, CodeLength: 6},
		Database: DatabaseConfig{
			Host: "localhost", Port: 5432, User: "postgres", Name: "shortener",
			SSLMode: "disable", MaxOpenConns: 25, MaxIdleConns: 5, ConnMaxLifetime: 300,
			PingTimeout: 5,
		},
		CacheConfig: CacheConfig{Enabled: true, Addr: "localhost", Port: 6379, DB: 0, TTL: 3600, PingTimeout: 5},
		Async:       AsyncConfig{Enabled: true, Workers: 4, QueueSize: 256},
	}
}

// ------------ Server ------------------
func (s *ConfigSuite) TestValidateSucceeds() {
	s.Require().NoError(s.cfg.validate())
}

func (s *ConfigSuite) TestValidateRejectsBadBaseURL() {
	badURLs := []string{"", "localhost:8080", "ftp://example.com"}
	for _, u := range badURLs {
		s.cfg.Server.BaseURL = u
		s.Require().Error(s.cfg.validate())
	}
}

func (s *ConfigSuite) TestValidatePassesURL() {
	urls := []string{"http://snapp.ir", "https://snapp.ir"}
	for _, u := range urls {
		s.cfg.Server.BaseURL = u
		s.Require().NoError(s.cfg.validate())
	}
}

func (s *ConfigSuite) TestValidateRejectsPort() {
	badPorts := []int{0, -1, 775673446}
	for _, p := range badPorts {
		s.cfg.Server.Port = p
		s.Require().ErrorContains(s.cfg.validate(), "server.port must be between 1 and 65535")
	}
}

func (s *ConfigSuite) TestValidatePassesPort() {
	s.cfg.Server.Port = 8080
	s.Require().NoError(s.cfg.validate())
}

func (s *ConfigSuite) TestValidateRejectsBadRateLimit() {
	for _, mutate := range []func(*RateLimitConfig){
		func(r *RateLimitConfig) { r.CreatePerMinute = 0 },
		func(r *RateLimitConfig) { r.Burst = -1 },
		func(r *RateLimitConfig) { r.FallbackPerMinute = 0 },
	} {
		s.SetupTest()
		mutate(&s.cfg.Server.RateLimitConfig)
		s.Require().ErrorContains(s.cfg.validate(), "server.rate_limit")
	}
}

// ------------ Service ------------------

func (s *ConfigSuite) TestValidateRejectsEmptyAlphabet() {
	s.cfg.Service.Alphabet = ""
	s.Require().Error(s.cfg.validate())
}

func (s *ConfigSuite) TestValidateAcceptsAlphabet() {
	s.cfg.Service.Alphabet = "ABCDEF"
	s.Require().NoError(s.cfg.validate())
}

func (s *ConfigSuite) TestValidateRejectsBadCodeLength() {
	badCode := []int{0, -1}
	for _, c := range badCode {
		s.cfg.Service.CodeLength = c
		s.Require().Error(s.cfg.validate())
	}
}

func (s *ConfigSuite) TestValidateRejectsBadLegacyCodeLength() {
	for _, c := range []int{0, -1} {
		s.cfg.Service.LegacyCodeLengths = []int{6, c}
		s.Require().ErrorContains(s.cfg.validate(), "service.legacy_code_lengths")
	}
}

func (s *ConfigSuite) TestValidateAcceptsCode() {
	s.cfg.Service.CodeLength = 5
	s.Require().NoError(s.cfg.validate())
}

// ------------ Version ------------------

func (s *ConfigSuite) TestValidateRejectsBadVersion() {
	badCode := []int{0, -1}
	for _, c := range badCode {
		s.cfg.Version.API = c
		s.Require().Error(s.cfg.validate())
	}
}

func (s *ConfigSuite) TestValidateAcceptsVersion() {
	s.cfg.Version.API = 5
	s.Require().NoError(s.cfg.validate())
}

// ------------ Database ------------------

func (s *ConfigSuite) TestValidateRejectsEmptyDatabaseHost() {
	cases := map[string]func(){
		"database.host must not be empty": func() { s.cfg.Database.Host = "" },
		"database.user must not be empty": func() { s.cfg.Database.User = "" },
		"database.name must not be empty": func() { s.cfg.Database.Name = "" },
	}
	for k, v := range cases {
		s.SetupTest()
		v()
		s.Require().ErrorContains(s.cfg.validate(), k)
	}
}

func (s *ConfigSuite) TestValidateRejectsDatabasePort() {
	badPorts := []int{0, -1, 775673446}
	for _, p := range badPorts {
		s.cfg.Database.Port = p
		s.Require().ErrorContains(s.cfg.validate(), "database.port must be between 1 and 65535")
	}
}

func (s *ConfigSuite) TestValidateRejectsDatabaseSSLMode() {
	s.cfg.Database.SSLMode = "some"
	s.Require().Error(s.cfg.validate())
}

func (s *ConfigSuite) TestValidatePassesSSLMode() {
	for m := range validSSLModes {
		s.cfg.Database.SSLMode = m
		s.Require().NoError(s.cfg.validate())
	}
}

func (s *ConfigSuite) TestValidateAcceptsEmptyPassword() {
	s.cfg.Database.Password = ""
	s.NoError(s.cfg.validate())
}

func (s *ConfigSuite) TestValidateRejectsNonPositiveMaxOpenConns() {
	badCode := []int{0, -1}
	for _, c := range badCode {
		s.cfg.Database.MaxOpenConns = c
		s.Require().Error(s.cfg.validate())
	}
}

func (s *ConfigSuite) TestValidateRejectsNegativeMaxIdleConns() {
	s.cfg.Database.MaxIdleConns = -1
	s.Require().Error(s.cfg.validate())
}

func (s *ConfigSuite) TestValidateRejectsIdleExceedingOpen() {
	s.cfg.Database.MaxIdleConns = 50
	s.cfg.Database.MaxOpenConns = 25
	s.Require().Error(s.cfg.validate())
}

func (s *ConfigSuite) TestValidateRejectsNonPositiveConnMaxLifetime() {
	s.cfg.Database.ConnMaxLifetime = 0
	s.Require().Error(s.cfg.validate())
}

// ------------ Cache ------------------

func (s *ConfigSuite) TestValidateSkipsCacheWhenDisabled() {
	s.cfg.CacheConfig = CacheConfig{Enabled: false}
	s.Require().NoError(s.cfg.validate())
}

func (s *ConfigSuite) TestValidateRejectsBadCacheSettings() {
	cases := map[string]func(){
		"cache.addr must not be empt": func() { s.cfg.CacheConfig.Addr = "" },
		"invalid port 0":              func() { s.cfg.CacheConfig.Port = 0 },
		"invalid db 15":               func() { s.cfg.CacheConfig.DB = 15 },
		"invalid ttl 0":               func() { s.cfg.CacheConfig.TTL = 0 },
		"invalid ping timeout 0":      func() { s.cfg.CacheConfig.PingTimeout = 0 },
	}
	for k, v := range cases {
		s.SetupTest()
		v()
		s.ErrorContains(s.cfg.validate(), k)
	}
}

// ------------ Async ------------------

func (s *ConfigSuite) TestValidateSkipsAsyncWhenDisabled() {
	s.cfg.Async = AsyncConfig{Enabled: false}
	s.Require().NoError(s.cfg.validate())
}

func (s *ConfigSuite) TestValidateRejectsBadWorkers() {
	for _, n := range []int{0, -1} {
		s.cfg.Async.Workers = n
		s.Require().Error(s.cfg.validate())
	}
}

func (s *ConfigSuite) TestValidateRejectsBadQueueSize() {
	for _, n := range []int{0, -1} {
		s.cfg.Async.QueueSize = n
		s.Require().Error(s.cfg.validate())
	}
}

func (s *ConfigSuite) TestValidateReportsEveryError() {
	s.cfg.Server.Port = 0
	s.cfg.Service.Alphabet = ""
	s.cfg.Async.Workers = 0

	err := s.cfg.validate()

	s.Require().Error(err)
	s.ErrorContains(err, "server.port")
	s.ErrorContains(err, "service.alphabet")
	s.ErrorContains(err, "async.workers")
}

func (s *ConfigSuite) TestLoadReadsConfigFile() {
	c, err := Load()
	s.Require().NoError(err)
	s.Require().Equal(8080, c.Server.Port)
	s.Require().Equal(9, c.Service.CodeLength)
	s.Require().Equal([]int{6}, c.Service.LegacyCodeLengths)
	s.Require().Equal(4, c.Async.Workers)
	s.Require().Equal(true, c.Async.Enabled)
	s.Require().Equal(true, c.CacheConfig.Enabled)
}

func (s *ConfigSuite) TestLoadEnvOverridesFile() {
	s.T().Setenv("APP_ASYNC_WORKERS", "16")
	s.T().Setenv("APP_SERVER_PORT", "9999")

	c, err := Load()

	s.Require().NoError(err)
	s.Require().Equal(16, c.Async.Workers)
	s.Require().Equal(9999, c.Server.Port)
}

func (s *ConfigSuite) TestLoadRejectsInvalidConfig() {
	s.T().Setenv("APP_ASYNC_QUEUE_SIZE", "0")

	_, err := Load()

	s.Require().Error(err)
	s.Require().ErrorContains(err, "invalid config")
	s.Require().ErrorContains(err, "async.queue_size must be positive")
}
