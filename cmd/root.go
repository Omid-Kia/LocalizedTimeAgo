package cmd

import (
	"os"
	"time"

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
	if err := rootCmd.Execute(); err != nil {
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
}

func initConfig() {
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
