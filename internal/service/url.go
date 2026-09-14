package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"onboarding.snapp.tech/onboarding/internal/config"
	"onboarding.snapp.tech/onboarding/internal/model"
	"onboarding.snapp.tech/onboarding/internal/repository"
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

// This method gets a `longURL` string from handler and return the `URLModel` model after validating url and generating short code
func (s *URLService) Shorten(ctx context.Context, longURL string) (model.URLModel, error) {
	longURL = strings.TrimSpace(longURL)
	if err := validate(longURL); err != nil {
		return model.URLModel{}, err
	}

	// In this part, we iterate through max attempts given by us. If a code is generated and doesn't exists in repo, it gets saved in repo and function returns the model and nil
	// if the code exists, loop continues until `u := model.URLModel{Code: code, LongURL: longURL}` returns no error which means code is unique and is savable in repo
	for range s.cfg.MaxAttempts {
		code, err := generateCode(s.cfg.CodeLength, s.cfg.Alphabet, s.rand)
		if err != nil {
			return model.URLModel{}, fmt.Errorf("error generating code: %w", err)
		}
		u := model.URLModel{Code: code, LongURL: longURL, CreatedAt: s.clock.Now()}
		err = s.repo.Save(ctx, u)
		switch {
		case errors.Is(err, repository.ErrExists):
			continue
		case err != nil:
			return model.URLModel{}, err
		default:
			return u, nil
		}
	}
	return model.URLModel{}, ErrCodeGeneration
}

// This function gets raw url, then validates it, if it was empty returns invalid url, then parses the string into url if url scemes doesn;t match http and https returns error then checks the host if it was empty returns error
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
	if u.Host == "" {
		return ErrInvalidURL
	}
	return nil
}

// generateCode returns a random string of codeLength characters drawn from alphabet.
//
// crypto/rand produces bytes in 0..255, but alphabet only has len(alphabet)
// valid indices (62 by default). Indexing directly would panic, so each byte is
// mapped into range with modulo.
//
// Modulo (%) is the remainder after division, as opposed to / which is how many
// times the divisor fits:
//
//	176 / 62 = 2     62 fits into 176 twice
//	176 % 62 = 52    2*62 = 124, and 176-124 = 52
//
// For any non-negative x, x % n always lands in 0..n-1 — it cannot reach n,
// because then n would have fit one more time. That is what makes it a range
// mapper. Values wrap around like a clock:
//
//	  0 % 62 = 0    -> alphabet[0]  = 'A'
//	 61 % 62 = 61   -> alphabet[61] = '9'
//	 62 % 62 = 0    -> alphabet[0]  = 'A'   (wrapped)
//	255 % 62 = 7    -> alphabet[7]  = 'H'
//
// Using / here would be a bug: 0/62=0 through 255/62=4, so every byte would
// collapse to one of the first five characters.
//
// Note that Go's % takes the sign of the dividend (-7 % 3 == -1, unlike Python's
// 2), so the 0..n-1 guarantee only holds for non-negative input. Bytes are
// unsigned, so that is not a concern here.
//
// KNOWN LIMITATION — modulo bias. 256 is not a multiple of 62:
//
//	256 = 4*62 + 8
//	indices 0..7  are reachable from 5 distinct byte values
//	indices 8..61 are reachable from 4
//
// so the first 8 characters of the alphabet appear about 25% more often than the
// rest. This is accepted here: crypto/rand still supplies the entropy, so codes
// remain unpredictable, and a 25% skew over a 62^6 (~5.7e10) keyspace does not
// meaningfully change collision odds. Removing it would require rejection
// sampling — discard any byte >= 256-(256%len(alphabet)) and redraw, so the
// remaining values divide evenly.
func generateCode(codeLength int, alphabet string, r io.Reader) (string, error) {
	// Length, not capacity: ReadFull fills up to len(b), so make([]byte, 0, n)
	// would read zero bytes and return an empty code
	b := make([]byte, codeLength)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b), nil
}

func (s *URLService) Resolve(ctx context.Context, code string) (model.URLModel, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return model.URLModel{}, repository.ErrNotFound
	}
	u, err := s.repo.GetByCode(ctx, code)
	if err != nil {
		return model.URLModel{}, err
	}
	return u, nil
}
