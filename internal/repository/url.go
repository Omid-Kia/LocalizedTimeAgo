package repository

import (
	"context"
	"errors"
	"sync"

	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/model"
)

type URLRepository interface {
	Save(ctx context.Context, u model.URLModel) error
	GetByCode(ctx context.Context, code string) (model.URLModel, error)
}

type MemoryURLRepo struct {
	mu   sync.RWMutex
	urls map[string]model.URLModel
}

var (
	ErrExists   = errors.New("code exists")
	ErrNotFound = errors.New("not found")
)

var _ URLRepository = (*MemoryURLRepo)(nil)

func NewURLMemoryRepo() *MemoryURLRepo {
	return &MemoryURLRepo{urls: make(map[string]model.URLModel)}
}

func (r *MemoryURLRepo) Save(ctx context.Context, u model.URLModel) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.urls[u.Code]; exists {
		return ErrExists
	}
	r.urls[u.Code] = u
	return nil

}

func (r *MemoryURLRepo) GetByCode(ctx context.Context, code string) (model.URLModel, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	u, ok := r.urls[code]
	if !ok {
		return model.URLModel{}, ErrNotFound
	}
	return u, nil
}
