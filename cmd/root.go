package cmd

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"onboarding.snapp.tech/onboarding/internal/config"
)

var cfg *config.Config

var rootCmd = &cobra.Command{
	Use:           "onboarding",
	Short:         "UrL shortner",
	Long:          "URL shortner",
	SilenceErrors: true,
	SilenceUsage:  true,
}

func Execute() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := rootCmd.ExecuteContext(ctx); err != nil {
		logrus.WithError(err).Fatal("root command failed")
	}
}

func init() {
	cobra.OnInitialize(func() {
		initConfig()
		setupLogger(cfg.Log.Level)
	})
	registerCommands()
}

func registerCommands() {
	rootCmd.AddCommand(serveCmd)
	rootCmd.AddCommand(migrateCmd)
}

func initConfig() {
	// Load .env into the process environment before Viper reads it, so secrets
	// live in one gitignored file instead of per-shell exports. A missing file
	// is not an error: in a real deployment the variables are already set by
	// the orchestrator and there is no .env at all.
	if err := godotenv.Load(); err != nil && !os.IsNotExist(err) {
		logrus.WithError(err).Fatal("Failed to load .env")
	}

	c, err := config.Load()
	if err != nil {
		logrus.WithError(err).Fatal("Failed to load config")
	}
	cfg = c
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
