package ratelimit

import (
	"context"
	"fmt"
	"time"
)

// Limit defines a single rate-limit bucket.
type Limit struct {
	Count     int           // number of allowed requests in the period
	Period    time.Duration // window duration
	KeyPrefix string        // prefix used to namespace the key
}

// LimiterCache defines the cache operations needed by BucketRateLimit.
type LimiterCache interface {
	Incr(ctx context.Context, key string, expiration time.Duration) (int64, error)
}

// BucketRateLimit implements rate limiting backed by an in-memory cache.
type BucketRateLimit struct {
	cache LimiterCache
}

// New creates a new BucketRateLimit.
func New(cache LimiterCache) *BucketRateLimit {
	return &BucketRateLimit{cache: cache}
}

// makeKey builds the key for a given identifier and limit.
func (b *BucketRateLimit) makeKey(identifier string, limit Limit) string {
	return fmt.Sprintf("rate_limit:%s:%s", limit.KeyPrefix, identifier)
}

// IsAnyLimited checks identifier against multiple limits.
// Returns true when any bucket is exhausted (request should be rejected).
func (b *BucketRateLimit) IsAnyLimited(ctx context.Context, identifier string, limits []Limit) bool {
	if b.cache == nil || len(limits) == 0 {
		return false
	}

	for _, limit := range limits {
		key := b.makeKey(identifier, limit)
		count, err := b.cache.Incr(ctx, key, limit.Period)
		if err != nil {
			return true // fail-closed on cache error
		}
		if int(count) > limit.Count {
			return true
		}
	}

	return false
}
