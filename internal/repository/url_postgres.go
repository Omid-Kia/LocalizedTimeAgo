package repository

import (
	"context"
	"errors"

	"gorm.io/gorm"
	"onboarding.snapp.tech/onboarding/internal/model"
)

type URLPostgresRepo struct {
	db *gorm.DB
}

var _ URLRepository = (*URLPostgresRepo)(nil)

func NewURLRepo(db *gorm.DB) *URLPostgresRepo {
	return &URLPostgresRepo{db: db}
}

func (r *URLPostgresRepo) Save(ctx context.Context, u model.URLModel) error {
	if err := r.db.WithContext(ctx).Create(&u).Error; err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return ErrExists
		}
		return err
	}
	return nil
}

func (r *URLPostgresRepo) GetByCode(ctx context.Context, code string) (model.URLModel, error) {
	var url model.URLModel
	if err := r.db.WithContext(ctx).Where("code = ?", code).First(&url).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.URLModel{}, ErrNotFound
		}
		return model.URLModel{}, err
	}
	return url, nil
}
