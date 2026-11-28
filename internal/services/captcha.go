package services

import (
	"context"
	"crypto/subtle"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/pkg/captcha"
	"github.com/onionj/lili-agent/pkg/logger"
)

// NormalizeDigits converts Persian and Arabic digits to ASCII digits.
func NormalizeDigits(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= '۰' && r <= '۹':
			b.WriteRune(r - '۰' + '0')
		case r >= '٠' && r <= '٩':
			b.WriteRune(r - '٠' + '0')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// CaptchaService issues and checks single-use image challenges stored in cache.
type CaptchaService struct {
	cache   *database.CacheManager
	logger  *logger.Logger
	enabled bool
}

func NewCaptchaService(cache *database.CacheManager, logger *logger.Logger, enabled bool) *CaptchaService {
	return &CaptchaService{cache: cache, logger: logger, enabled: enabled}
}

func (s *CaptchaService) Enabled() bool { return s.enabled }

func (s *CaptchaService) New(ctx context.Context) (*types.CaptchaResponse, *types.APIError) {
	answer, img := captcha.New()
	id := uuid.New().String()
	if err := s.cache.Set(ctx, fmt.Sprintf(string(types.CacheKeyCaptcha), id), answer, types.CacheTTLCaptcha); err != nil {
		s.logger.Error("failed to store captcha", map[string]any{"error": err})
		return nil, types.ErrInternalError
	}
	return &types.CaptchaResponse{ID: id, Image: img}, nil
}

// Verify consumes the challenge (GetDel): right or wrong, an id works only once.
func (s *CaptchaService) Verify(ctx context.Context, id, answer string) bool {
	if !s.enabled {
		return true
	}
	if id == "" || len(id) > 64 {
		return false
	}
	want, err := s.cache.GetDel(ctx, fmt.Sprintf(string(types.CacheKeyCaptcha), id))
	if err != nil {
		return false
	}
	got := strings.TrimSpace(NormalizeDigits(answer))
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}
