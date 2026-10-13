package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"

	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/config"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/model"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/repository"
)

type URLService struct {
	repo  repository.URLRepository
	cfg   config.ServiceConfig
	clock Clock
	rand  io.Reader
}

var (
	ErrInvalidURL     = errors.New("url must be a valid http or https address")
	ErrCodeGeneration = errors.New("could not generate a unique code")
)

func NewURLService(repo repository.URLRepository, cfg config.ServiceConfig, clock Clock, rand io.Reader) *URLService {
	return &URLService{
		repo:  repo,
		cfg:   cfg,
		clock: clock,
		rand:  rand,
	}
}

func (s *URLService) Shorten(ctx context.Context, longURL string) (model.URLModel, error) {
	longURL = strings.TrimSpace(longURL)
	if err := validate(longURL); err != nil {
		return model.URLModel{}, err
	}

	code, err := generateCode(s.cfg.CodeLength, s.cfg.Alphabet, s.rand)
	if err != nil {
		return model.URLModel{}, fmt.Errorf("%w: %w", ErrCodeGeneration, err)
	}
	u := model.URLModel{
		Code:      code,
		LongURL:   longURL,
		CreatedAt: s.clock.Now(),
	}
	if err := s.repo.Save(ctx, u); err != nil {
		return model.URLModel{}, err
	}
	return u, nil
}

func validate(raw string) error {
	if raw == "" {
		return ErrInvalidURL
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil {
		return ErrInvalidURL
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ErrInvalidURL
	}
	if !strings.Contains(u.Hostname(), ".") {
		return ErrInvalidURL
	}
	return nil
}

// reads 6 random bytes, maps each to one character of the 62-char alphabet by modulo, returns the string.
func generateCode(codeLength int, alphabet string, r io.Reader) (string, error) {
	b := make([]byte, codeLength)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", err
	}
	for i := range b {
		m := int(b[i]) % len(alphabet)
		b[i] = alphabet[m]
	}
	return string(b), nil
}

func (s *URLService) validLength(n int) bool {
	return n == s.cfg.CodeLength || slices.Contains(s.cfg.LegacyCodeLengths, n)
}

func (s *URLService) Resolve(ctx context.Context, code string) (model.URLModel, error) {
	code = strings.TrimSpace(code)
	if !s.validLength(len(code)) || strings.Trim(code, s.cfg.Alphabet) != "" {
		return model.URLModel{}, repository.ErrNotFound
	}
	u, err := s.repo.GetByCode(ctx, code)
	if err != nil {
		return model.URLModel{}, err
	}
	return u, nil
}
