package cmd

import (
	"fmt"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/db"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/llmbench"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/model"
)

var migrateCmd = &cobra.Command{
	Use:   "migrate",
	Short: "migrate database",
	Long:  "migrate database",
	RunE:  runMigrate,
}

func runMigrate(cmd *cobra.Command, _ []string) error {
	gormDB, err := db.Open(cmd.Context(), cfg.Database)
	if err != nil {
		return fmt.Errorf("error opening database connection on migrate %w", err)
	}
	defer db.Close(gormDB)

	logrus.WithFields(logrus.Fields{
		"host":     cfg.Database.Host,
		"port":     cfg.Database.Port,
		"database": cfg.Database.Name,
	}).Info("running migrations")

	if err := gormDB.WithContext(cmd.Context()).AutoMigrate(append([]any{&model.URLModel{}}, llmbench.Models()...)...); err != nil {
		logrus.WithError(err).Error("migrating database")
		return fmt.Errorf("error %w", err)
	}
	logrus.Info("migration complete")
	return nil
}
