package cmd

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"time"

	echootel "github.com/labstack/echo-otel/v4"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"onboarding.snapp.tech/onboarding/internal/cache"
	"onboarding.snapp.tech/onboarding/internal/db"
	"onboarding.snapp.tech/onboarding/internal/handler"
	"onboarding.snapp.tech/onboarding/internal/repository"
	"onboarding.snapp.tech/onboarding/internal/service"
	"onboarding.snapp.tech/onboarding/internal/telemetry"
)

var port int

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "start http server",
	Long:  "Start http server",
	RunE:  runServe,
}

func init() {
	serveCmd.Flags().IntVarP(&port, "port", "p", 0, "port to listen")
}

func runServe(cmd *cobra.Command, _ []string) error {
	if cmd.Flags().Changed("port") {
		logrus.WithFields(logrus.Fields{
			"config_port": cfg.Server.Port,
			"flag_port":   port,
		}).Debug("port overridden by --port")
		cfg.Server.Port = port
	}
	ctx := cmd.Context()

	gormDB, err := db.Open(ctx, cfg.Database)
	if err != nil {
		// Postgres is the source of truth, so a failure here is fatal. Returning
		// the error lets Cobra print it and exit non-zero, which is what a
		// supervisor needs to see. ctx.Done() only hands back a channel: calling
		// it cancels nothing, and receiving on it blocks until SIGINT.
		return fmt.Errorf("open database: %w", err)
	}
	defer db.Close(gormDB)

	tp, err := telemetry.NewTracerProvider(ctx, cfg.Telemetry)
	if err != nil {
		logrus.WithError(err).Error("error estabilishing telmetry provider")
		tp = nil
	}
	reg := prometheus.NewRegistry()
	metrics := telemetry.New(reg)
	var repo repository.URLRepository = repository.NewURLRepo(gormDB)

	var asyncRepo *repository.AsyncURLRepo
	if cfg.Async.Enabled {
		asyncRepo = repository.NewAsyncURLRepo(repo, cfg.Async, metrics)
		asyncRepo.Start()
		repo = asyncRepo
	}
	if cfg.CacheConfig.Enabled {
		ch, err := cache.Open(ctx, cfg.CacheConfig)
		if err != nil {
			logrus.WithError(err).Error("error opening cache repo")
		} else {
			defer cache.Close(ch)
			repo = repository.NewRedisURLRepo(repo, ch, cfg.CacheConfig, metrics)
		}

	}

	svc := service.NewURLService(repo, cfg.Service, service.SystemClock(), rand.Reader)
	urlHandler := handler.NewURLHandler(svc, cfg.Server.BaseURL)

	server := newServer(urlHandler, metrics, reg)

	serverError := make(chan error, 1)

	go func() {
		addr := fmt.Sprintf(":%d", cfg.Server.Port)
		logrus.WithField("port", cfg.Server.Port).Info("starting on port")
		if err := server.Start(addr); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverError <- err
		}
	}()

	// Signal notification comes from upperhand ctx which is created in root execute and passed in cmd so we don't need to observe signal notify here, it gets embeded inside that context and when passed around, here it will be received
	select {
	case srvErr := <-serverError:
		return fmt.Errorf("start server on port %d with error %w", cfg.Server.Port, srvErr)
	case <-ctx.Done():
		logrus.Info("shutdown signal received")
	}

	// shutdownCtx must be different contex from upperhand context because when that context gets cancelled or done, it is dead and cannot be observed here
	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Duration(cfg.Server.ShutdownTimeout)*time.Second)
	defer cancel()
	shutdownErr := server.Shutdown(shutdownCtx)

	// Drain after the server is down, on both paths: every queued job is a 201
	// the client already received, so the write is owed. Ordering is
	// load-bearing — closing the queue while a request is still in flight would
	// panic that request with "send on closed channel". Bounded by shutdownCtx,
	// which server.Shutdown has already been spending from, so the whole
	// shutdown stays inside one shutdown_timeout budget.
	if asyncRepo != nil {
		if err := asyncRepo.Stop(shutdownCtx); err != nil {
			logrus.WithError(err).Error("async queue did not drain before timeout")
		}
	}

	if tp != nil {
		if err := tp.Shutdown(shutdownCtx); err != nil {
			logrus.WithError(err).Error("error shutting down telemetry provider")
		}
	}
	// The deferred db.Close runs after this returns, by which point no worker
	// still holds a connection.
	if shutdownErr != nil {
		return fmt.Errorf("graceful shutdown: %w", shutdownErr)
	}
	logrus.Info("server stopped")
	return nil
}

func newServer(h *handler.URLHandler, m *telemetry.Metrics, g prometheus.Gatherer) *echo.Echo {
	e := echo.New()

	e.Use(middleware.RequestID())
	e.Use(echootel.NewMiddlewareWithConfig(echootel.Config{
		ServerName: cfg.Telemetry.ServiceName,
		Skipper: func(c echo.Context) bool {
			p := c.Path()
			return p == "/metrics" || p == "/health"
		},
	}))
	e.Use(requestLogger())
	e.Use(handler.Metrics(m))
	e.Use(middleware.Recover())

	e.GET("/metrics", echo.WrapHandler(promhttp.HandlerFor(g, promhttp.HandlerOpts{})))
	e.GET("/health", func(c echo.Context) error {
		return c.JSON(http.StatusOK, map[string]string{"status": "success"})
	})

	api := e.Group("/api")
	version := api.Group(fmt.Sprintf("/v%d", cfg.Version.API))
	urls := version.Group("/urls")
	urls.POST("", h.Create)
	e.GET("/:code", h.Redirect)
	return e
}

func requestLogger() echo.MiddlewareFunc {
	return middleware.RequestLoggerWithConfig(middleware.RequestLoggerConfig{
		LogStatus:    true,
		LogRemoteIP:  true,
		LogURI:       true,
		LogMethod:    true,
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
				"user_agent": v.UserAgent,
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
