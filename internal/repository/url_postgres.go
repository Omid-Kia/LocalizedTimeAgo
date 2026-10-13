package repository

import (
	"context"
	"errors"

	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/model"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"gorm.io/gorm"
)

type URLPostgresRepo struct {
	db *gorm.DB
}

var _ URLRepository = (*URLPostgresRepo)(nil)

func NewURLRepo(db *gorm.DB) *URLPostgresRepo {
	return &URLPostgresRepo{db: db}
}

func (r *URLPostgresRepo) Save(ctx context.Context, u model.URLModel) error {
	ctx, span := telemetry.Tracer().Start(ctx, "postgres.Save")
	defer span.End()
	if err := r.db.WithContext(ctx).Create(&u).Error; err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			span.SetAttributes(attribute.String("db.result", "exists"))
			return ErrExists
		}
		span.RecordError(err)
		return err
	}
	span.SetAttributes(attribute.String("db.result", "ok"))
	return nil
}

func (r *URLPostgresRepo) GetByCode(ctx context.Context, code string) (model.URLModel, error) {
	ctx, span := telemetry.Tracer().Start(ctx, "postgres.GetByCode")
	defer span.End()
	var url model.URLModel
	if err := r.db.WithContext(ctx).Where("code = ?", code).First(&url).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			span.SetAttributes(attribute.String("db.result", "not found"))
			return model.URLModel{}, ErrNotFound
		}
		span.RecordError(err)
		return model.URLModel{}, err
	}
	span.SetAttributes(attribute.String("db.result", "ok"))
	return url, nil
}
