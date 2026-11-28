package ratelimit

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

type mockCache struct {
	mu     sync.Mutex
	counts map[string]int64
}

func newMockCache() *mockCache {
	return &mockCache{
		counts: make(map[string]int64),
	}
}

func (m *mockCache) Incr(ctx context.Context, key string, expiration time.Duration) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counts[key]++
	return m.counts[key], nil
}

func TestRateLimit_UnderLimit(t *testing.T) {
	cache := newMockCache()
	rl := New(cache)

	limits := []Limit{
		{Count: 3, Period: time.Minute, KeyPrefix: "req"},
	}

	assert.False(t, rl.IsAnyLimited(context.Background(), "127.0.0.1", limits))
	assert.False(t, rl.IsAnyLimited(context.Background(), "127.0.0.1", limits))
	assert.False(t, rl.IsAnyLimited(context.Background(), "127.0.0.1", limits))
}

func TestRateLimit_OverLimit(t *testing.T) {
	cache := newMockCache()
	rl := New(cache)

	limits := []Limit{
		{Count: 2, Period: time.Minute, KeyPrefix: "req"},
	}

	assert.False(t, rl.IsAnyLimited(context.Background(), "127.0.0.1", limits)) // 1
	assert.False(t, rl.IsAnyLimited(context.Background(), "127.0.0.1", limits)) // 2
	assert.True(t, rl.IsAnyLimited(context.Background(), "127.0.0.1", limits))  // 3 -> limited
}

func TestRateLimit_MultipleLimits(t *testing.T) {
	cache := newMockCache()
	rl := New(cache)

	limits := []Limit{
		{Count: 2, Period: time.Second, KeyPrefix: "sec"},
		{Count: 10, Period: time.Minute, KeyPrefix: "min"},
	}

	assert.False(t, rl.IsAnyLimited(context.Background(), "127.0.0.1", limits))
	assert.False(t, rl.IsAnyLimited(context.Background(), "127.0.0.1", limits))
	assert.True(t, rl.IsAnyLimited(context.Background(), "127.0.0.1", limits))
}
