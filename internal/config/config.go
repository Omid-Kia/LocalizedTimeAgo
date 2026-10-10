package config

import (
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/spf13/viper"
)

type Config struct {
	Server      ServerConfig    `mapstructure:"server"`
	Log         LogConfig       `mapstructure:"log"`
	Version     VersionConfig   `mapstructure:"version"`
	Service     ServiceConfig   `mapstructure:"service"`
	Database    DatabaseConfig  `mapstructure:"database"`
	CacheConfig CacheConfig     `mapstructure:"cache"`
	Async       AsyncConfig     `mapstructure:"async"`
	Telemetry   TelemetryConfig `mapstructure:"telemetry"`
}

type ServerConfig struct {
	Port            int             `mapstructure:"port"`
	BaseURL         string          `mapstructure:"base_url"`
	ShutdownTimeout int             `mapstructure:"shutdown_timeout"`
	AllowedOrigins  []string        `mapstructure:"allowed_origins"`
	RateLimitConfig RateLimitConfig `mapstructure:"rate_limit"`
}

type RateLimitConfig struct {
	CreatePerMinute   int `mapstructure:"create_per_minute"`
	Burst             int `mapstructure:"burst"`
	FallbackPerMinute int `mapstructure:"fallback_per_minute"`
}

type LogConfig struct {
	Level string `mapstructure:"level"`
}

type VersionConfig struct {
	Major int `mapstructure:"major"`
	Minor int `mapstructure:"minor"`
	Patch int `mapstructure:"patch"`
	API   int `mapstructure:"api"`
}

type ServiceConfig struct {
	Alphabet          string `mapstructure:"alphabet"`
	CodeLength        int    `mapstructure:"code_length"`
	LegacyCodeLengths []int  `mapstructure:"legacy_code_lengths"`
}

type DatabaseConfig struct {
	Host            string `mapstructure:"host"`
	Port            int    `mapstructure:"port"`
	User            string `mapstructure:"user"`
	Name            string `mapstructure:"name"`
	SSLMode         string `mapstructure:"ssl_mode"`
	Password        string `mapstructure:"password"`
	MaxOpenConns    int    `mapstructure:"max_open_conns"`
	MaxIdleConns    int    `mapstructure:"max_idle_conns"`
	ConnMaxLifetime int    `mapstructure:"conn_max_lifetime"`
	PingTimeout     int    `mapstructure:"ping_timeout"`
}

type CacheConfig struct {
	Enabled     bool   `mapstructure:"enabled"`
	Addr        string `mapstructure:"addr"`
	Port        int    `mapstructure:"port"`
	DB          int    `mapstructure:"db"`
	TTL         int    `mapstructure:"ttl"`
	PingTimeout int    `mapstructure:"ping_timeout"`
	Password    string `mapstructure:"password"`
}

type AsyncConfig struct {
	Enabled   bool `mapstructure:"enabled"`
	Workers   int  `mapstructure:"workers"`
	QueueSize int  `mapstructure:"queue_size"`
}

type TelemetryConfig struct {
	Enabled     bool    `mapstructure:"enabled"`
	Endpoint    string  `mapstructure:"endpoint"`
	ServiceName string  `mapstructure:"service_name"`
	SampleRatio float64 `mapstructure:"sample_ratio"`
}

func Load() (*Config, error) {
	v := viper.New()

	v.SetDefault("server.port", 8080)
	v.SetDefault("server.base_url", "http://localhost:8080")
	v.SetDefault("server.shutdown_timeout", 10)
	v.SetDefault("server.allowed_origins", []string{"http://localhost:5173"})

	v.SetDefault("server.rate_limit.create_per_minute", 30)
	v.SetDefault("server.rate_limit.burst", 10)
	v.SetDefault("server.rate_limit.fallback_per_minute", 30)

	v.SetDefault("log.level", "info")

	v.SetDefault("version.api", 1)
	v.SetDefault("version.major", 1)
	v.SetDefault("version.minor", 0)
	v.SetDefault("version.patch", 0)

	v.SetDefault("service.code_length", 9)
	v.SetDefault("service.legacy_code_lengths", []int{6})
	v.SetDefault("service.alphabet", "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789")

	v.SetDefault("database.host", "localhost")
	v.SetDefault("database.port", 5432)
	v.SetDefault("database.user", "postgres")
	v.SetDefault("database.name", "shortener")
	v.SetDefault("database.ssl_mode", "disable")
	v.SetDefault("database.password", "")
	v.SetDefault("database.max_open_conns", 25)
	v.SetDefault("database.max_idle_conns", 5)
	v.SetDefault("database.conn_max_lifetime", 300)
	v.SetDefault("database.ping_timeout", 5)

	v.SetDefault("cache.enabled", true)
	v.SetDefault("cache.addr", "localhost")
	v.SetDefault("cache.port", 6379)
	v.SetDefault("cache.db", 0)
	v.SetDefault("cache.ttl", 3600)
	v.SetDefault("cache.ping_timeout", 5)
	v.SetDefault("cache.password", "")

	v.SetDefault("async.enabled", true)
	v.SetDefault("async.workers", 4)
	v.SetDefault("async.queue_size", 256)

	v.SetDefault("telemetry.enabled", true)
	v.SetDefault("telemetry.endpoint", "localhost:4317")
	v.SetDefault("telemetry.service_name", "url-shortener")
	v.SetDefault("telemetry.sample_ratio", 1.0)

	v.SetConfigName("config")
	v.SetConfigType("yaml")
	v.AddConfigPath(".")
	v.AddConfigPath("./internal/config")

	if err := v.ReadInConfig(); err != nil {
		var notFound viper.ConfigFileNotFoundError
		if !errors.As(err, &notFound) {
			return nil, fmt.Errorf("read config file error: %w", err)
		}
	}
	v.SetEnvPrefix("APP")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	var c Config
	if err := v.Unmarshal(&c); err != nil {
		return nil, fmt.Errorf("unmarshal config error: %w", err)
	}
	c.Server.BaseURL = strings.TrimRight(c.Server.BaseURL, "/")

	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	return &c, nil
}

// validSSLModes is libpq's fixed set of sslmode values. It is not a boolean:
// "false" is rejected by the driver as an invalid value rather than read as
// "off". require encrypts without verifying the server; verify-full is the
// only value that authenticates it.
var validSSLModes = map[string]bool{
	"disable":     true,
	"allow":       true,
	"prefer":      true,
	"require":     true,
	"verify-ca":   true,
	"verify-full": true,
}

func sortedSSLModes() []string {
	modes := make([]string, 0, len(validSSLModes))
	for m := range validSSLModes {
		modes = append(modes, m)
	}
	sort.Strings(modes)
	return modes
}

func (c *Config) validate() error {
	var errs []error

	if c.Server.Port < 1 || c.Server.Port > 65535 {
		errs = append(errs, errors.New("server.port must be between 1 and 65535"))
	}
	if c.Server.BaseURL == "" {
		errs = append(errs, errors.New("server.base_url must not be empty"))
	} else if u, err := url.ParseRequestURI(c.Server.BaseURL); err != nil {
		errs = append(errs, fmt.Errorf("server.base_url is not a valid URL: %w", err))
	} else if u.Scheme != "http" && u.Scheme != "https" {
		errs = append(errs, fmt.Errorf("server.base_url scheme must be http or https, got %q", u.Scheme))
	}
	if c.Server.RateLimitConfig.CreatePerMinute <= 0 || c.Server.RateLimitConfig.Burst <= 0 || c.Server.RateLimitConfig.FallbackPerMinute <= 0 {
		errs = append(errs, fmt.Errorf("server.rate_limit values must be positive, got %+v", c.Server.RateLimitConfig))
	}
	if c.Service.Alphabet == "" {
		errs = append(errs, errors.New("service.alphabet must not be empty"))
	}
	if c.Service.CodeLength <= 0 {
		errs = append(errs, fmt.Errorf("service.code_length must be positive, got %d", c.Service.CodeLength))
	}
	for _, l := range c.Service.LegacyCodeLengths {
		if l <= 0 {
			errs = append(errs, fmt.Errorf("service.legacy_code_lengths must be positive, got %d", l))
		}
	}

	if c.Version.API <= 0 {
		errs = append(errs, fmt.Errorf("version.api must be positive, got %d", c.Version.API))
	}

	if c.Database.Host == "" {
		errs = append(errs, errors.New("database.host must not be empty"))
	}
	if c.Database.Port < 1 || c.Database.Port > 65535 {
		errs = append(errs, fmt.Errorf("database.port must be between 1 and 65535, got %d", c.Database.Port))
	}
	if c.Database.User == "" {
		errs = append(errs, errors.New("database.user must not be empty"))
	}
	if c.Database.Name == "" {
		errs = append(errs, errors.New("database.name must not be empty"))
	}
	// An empty password is deliberately allowed: local Postgres using trust
	// authentication needs none, and rejecting it would break that setup.
	if !validSSLModes[c.Database.SSLMode] {
		errs = append(errs, fmt.Errorf("database.ssl_mode must be one of %s, got %q",
			strings.Join(sortedSSLModes(), ", "), c.Database.SSLMode))
	}
	if c.Database.MaxOpenConns <= 0 {
		errs = append(errs, fmt.Errorf("database.max_open_conns must be positive, got %d", c.Database.MaxOpenConns))
	}
	if c.Database.MaxIdleConns < 0 {
		errs = append(errs, fmt.Errorf("database.max_idle_conns must not be negative, got %d", c.Database.MaxIdleConns))
	}
	// Go silently clamps idle to open, so a config claiming otherwise is a lie
	// worth rejecting rather than quietly honouring.
	if c.Database.MaxOpenConns > 0 && c.Database.MaxIdleConns > c.Database.MaxOpenConns {
		errs = append(errs, fmt.Errorf("database.max_idle_conns (%d) must not exceed database.max_open_conns (%d)",
			c.Database.MaxIdleConns, c.Database.MaxOpenConns))
	}
	if c.Database.ConnMaxLifetime <= 0 {
		errs = append(errs, fmt.Errorf("database.conn_max_lifetime must be positive, got %d", c.Database.ConnMaxLifetime))
	}

	if c.CacheConfig.Enabled {
		if c.CacheConfig.Addr == "" {
			errs = append(errs, fmt.Errorf("cache.addr must not be empt"))
		}
		if c.CacheConfig.Port < 1 || c.CacheConfig.Port > 65535 {
			errs = append(errs, fmt.Errorf("invalid port %d", c.CacheConfig.Port))
		}
		if c.CacheConfig.DB < 0 || c.CacheConfig.DB >= 15 {
			errs = append(errs, fmt.Errorf("invalid db %d", c.CacheConfig.DB))
		}
		if c.CacheConfig.TTL <= 0 {
			errs = append(errs, fmt.Errorf("invalid ttl %d", c.CacheConfig.TTL))
		}
		if c.CacheConfig.PingTimeout <= 0 {
			errs = append(errs, fmt.Errorf("invalid ping timeout %d", c.CacheConfig.PingTimeout))
		}
	}

	if c.Async.Enabled {
		if c.Async.Workers <= 0 {
			errs = append(errs, fmt.Errorf("async.workers must be positive, got %d", c.Async.Workers))
		}
		// Rejected rather than tolerated: make(chan T, 0) is an unbuffered
		// channel, which would silently undo the buffering decision.
		if c.Async.QueueSize <= 0 {
			errs = append(errs, fmt.Errorf("async.queue_size must be positive, got %d", c.Async.QueueSize))
		}
	}

	if c.Telemetry.Enabled {
		if c.Telemetry.Endpoint == "" {
			errs = append(errs, errors.New("telemetry.endpoint must not be empty"))
		}
		if c.Telemetry.ServiceName == "" {
			errs = append(errs, errors.New("telemetry.service_name must not be empty"))
		}
		// Zero would record nothing while looking configured; above one is meaningless.
		if c.Telemetry.SampleRatio <= 0 || c.Telemetry.SampleRatio > 1 {
			errs = append(errs, fmt.Errorf("telemetry.sample_ratio must be between 0 and 1, got %v", c.Telemetry.SampleRatio))
		}
	}
	return errors.Join(errs...)
}
