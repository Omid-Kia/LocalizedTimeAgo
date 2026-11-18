package cmd

import (
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"time"

	echootel "github.com/labstack/echo-otel/v4"
	"github.com/labstack/echo/v4"
	echomw "github.com/labstack/echo/v4/middleware"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/cache"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/db"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/guide"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/handler"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/llmbench"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/middleware"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/repository"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/service"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/telemetry"
)

var port int

//go:embed web/repo-chain.html
var demoPage string

//go:embed web/index.html
var homePage string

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
	limiterStore := echomw.RateLimiterStore(middleware.NewMemoryLimiter(
		cfg.Server.RateLimitConfig.FallbackPerMinute,
		cfg.Server.RateLimitConfig.Burst,
	))

	if cfg.CacheConfig.Enabled {
		ch, err := cache.Open(ctx, cfg.CacheConfig)
		if err != nil {
			logrus.WithError(err).Error("error opening cache repo")
		} else {
			defer cache.Close(ch)
			repo = repository.NewRedisURLRepo(repo, ch, cfg.CacheConfig, metrics)
			limiterStore = middleware.NewHybridLimiter(ch, int64(cfg.Server.RateLimitConfig.CreatePerMinute), time.Minute, limiterStore)
		}

	}

	svc := service.NewURLService(repo, cfg.Service, service.SystemClock(), rand.Reader)
	urlHandler := handler.NewURLHandler(svc, cfg.Server.BaseURL)

	server := newServer(urlHandler, metrics, reg, limiterStore)
	if benchCfg := llmbench.ConfigFromEnv(); benchCfg.Enabled {
		bench, err := llmbench.New(ctx, benchCfg, gormDB)
		if err != nil {
			logrus.WithError(err).Error("llm bench disabled: invalid configuration")
		} else {
			bench.Register(server)
			logrus.WithField("path", llmbench.Path).Info("llm bench enabled")
		}
	}

	serverError := make(chan error, 1)

	go func() {
		addr := fmt.Sprintf(":%d", cfg.Server.Port)
		logrus.WithField("port", cfg.Server.Port).Info("starting on port")
		if err := server.Start(addr); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverError <- err
		}
	}()

	select {
	case srvErr := <-serverError:
		return fmt.Errorf("start server on port %d with error %w", cfg.Server.Port, srvErr)
	case <-ctx.Done():
		logrus.Info("shutdown signal received")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Duration(cfg.Server.ShutdownTimeout)*time.Second)
	defer cancel()
	shutdownErr := server.Shutdown(shutdownCtx)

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

	if shutdownErr != nil {
		return fmt.Errorf("graceful shutdown: %w", shutdownErr)
	}
	logrus.Info("server stopped")
	return nil
}

func newServer(h *handler.URLHandler, m *telemetry.Metrics, g prometheus.Gatherer, limiter echomw.RateLimiterStore) *echo.Echo {
	e := echo.New()
	e.IPExtractor = echo.ExtractIPFromXFFHeader()
	e.Use(echomw.RequestID())
	e.Use(echootel.NewMiddlewareWithConfig(echootel.Config{
		ServerName: cfg.Telemetry.ServiceName,
		Skipper: func(c echo.Context) bool {
			p := c.Path()
			return p == "/metrics" || p == "/health"
		},
	}))
	e.Use(middleware.RequestLogger())
	e.Use(middleware.Metrics(m))
	e.Use(echomw.Recover())
	e.Use(echomw.CORSWithConfig(echomw.CORSConfig{
		AllowOrigins: cfg.Server.AllowedOrigins,
		AllowMethods: []string{http.MethodGet, http.MethodPost},
	}))

	e.GET("/metrics", echo.WrapHandler(promhttp.HandlerFor(g, promhttp.HandlerOpts{})))
	e.GET("/health", func(c echo.Context) error {
		return c.JSON(http.StatusOK, map[string]string{"status": "success"})
	})
	e.GET("/demo", func(c echo.Context) error {
		return c.HTML(http.StatusOK, demoPage)
	})
	e.GET("/", func(c echo.Context) error {
		return c.HTML(http.StatusOK, homePage)
	})

	api := e.Group("/api")
	version := api.Group(fmt.Sprintf("/v%d", cfg.Version.API))
	urls := version.Group("/urls")
	urls.POST("", h.Create, middleware.RateLimit(limiter))
	e.GET(guide.KubernetesPath, guide.Kubernetes)
	e.GET("/:code", h.Redirect)
	return e
}
