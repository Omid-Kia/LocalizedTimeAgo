package config

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/spf13/viper"
)

type Config struct {
	Server  ServerConfig  `mapstructure:"server"`
	Log     LogConfig     `mapstructure:"log"`
	Version VersionConfig `mapstructure:"version"`
	Service ServiceConfig `mapstructure:"service"`
}

type ServerConfig struct {
	Port            int    `mapstructure:"port"`
	BaseURL         string `mapstructure:"base_url"`
	ShutdownTimeout int    `mapstructure:"shutdown_timeout"`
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
	Alphabet    string `mapstructure:"alphabet"`
	MaxAttempts int    `mapstructure:"max_attempts"`
	CodeLength  int    `mapstructure:"code_length"`
}

func Load() (*Config, error) {
	v := viper.New()

	v.SetDefault("server.port", 8080)
	v.SetDefault("server.base_url", "http://localhost:8080")
	v.SetDefault("server.shutdown_timeout", 10)

	v.SetDefault("log.level", "info")

	v.SetDefault("version.api", 1)
	v.SetDefault("version.major", 1)
	v.SetDefault("version.minor", 0)
	v.SetDefault("version.patch", 0)

	v.SetDefault("service.max_attempts", 5)
	v.SetDefault("service.code_length", 6)
	v.SetDefault("service.alphabet", "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789")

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

	if c.Service.Alphabet == "" {
		errs = append(errs, errors.New("service.alphabet must not be empty"))
	}
	if c.Service.CodeLength <= 0 {
		errs = append(errs, fmt.Errorf("service.code_length must be positive, got %d", c.Service.CodeLength))
	}
	if c.Service.MaxAttempts <= 0 {
		errs = append(errs, fmt.Errorf("service.max_attempts must be positive, got %d", c.Service.MaxAttempts))
	}

	if c.Version.API <= 0 {
		errs = append(errs, fmt.Errorf("version.api must be positive, got %d", c.Version.API))
	}

	return errors.Join(errs...)
}
