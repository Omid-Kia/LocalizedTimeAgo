package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"github.com/sirupsen/logrus"
	"onboarding.snapp.tech/onboarding/internal/config"
	"onboarding.snapp.tech/onboarding/internal/handler"
	"onboarding.snapp.tech/onboarding/internal/repository"
	"onboarding.snapp.tech/onboarding/internal/service"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		logrus.Fatalf("config error: %v", err)
	}
	setupLogger(cfg.Log.Level)

	e := echo.New()
	e.Use(middleware.RequestID())
	e.Use(requestLogger())
	e.Use(middleware.Recover())
	e.GET("/health", func(c echo.Context) error {
		return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
	})
	repo := repository.NewURLRepo()
	urlHandler := setupURLHandler(repo, *cfg)

	api := e.Group("/api")
	version := api.Group(fmt.Sprintf("/v%d", cfg.Version.API))
	urls := version.Group("/urls")
	urls.POST("", urlHandler.Create)

	e.GET("/:code", urlHandler.Redirect)
	go func() {
		if err := e.Start(fmt.Sprintf(":%s", cfg.Server.Port)); err != nil && err != http.ErrServerClosed {
			logrus.Fatalf("server shutdown: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	<-quit
	logrus.Info("shutting down")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := e.Shutdown(ctx); err != nil {
		logrus.Errorf("shutting down: %v", err)
	}

}

func setupLogger(lvl string) {
	logrus.SetFormatter(&logrus.JSONFormatter{
		TimestampFormat: time.RFC3339,
	})
	logrus.SetOutput(os.Stdout)
	level, err := logrus.ParseLevel(lvl)
	if err != nil {
		level = logrus.InfoLevel
	}
	logrus.SetLevel(level)
}

func setupURLHandler(repo repository.URLRepository, cfg config.Config) *handler.URLHandler {
	srvc := service.NewURLService(repo, cfg.Service)
	return handler.NewURLHandler(srvc, cfg.Server.BaseURL)
}

func requestLogger() echo.MiddlewareFunc {
	return middleware.RequestLoggerWithConfig(middleware.RequestLoggerConfig{
		LogStatus:    true,
		LogURI:       true,
		LogMethod:    true,
		LogLatency:   true,
		LogRemoteIP:  true,
		LogUserAgent: true,
		LogError:     true,
		LogRequestID: true,
		HandleError:  true,
		LogValuesFunc: func(c echo.Context, v middleware.RequestLoggerValues) error {
			entry := logrus.WithFields(logrus.Fields{
				"method":     v.Method,
				"uri":        v.URI,
				"status":     v.Status,
				"latency_ms": v.Latency.Milliseconds(),
				"remote_ip":  v.RemoteIP,
				"request_id": v.RequestID,
			})
			if v.Error != nil {
				entry = entry.WithError(v.Error)
			}
			switch v.Status / 100 {
			case 5:
				entry.Error("request failed")
			case 4:
				entry.Warn("client error")
			default:
				entry.Info("request")
			}
			return nil
		},
	})
}
