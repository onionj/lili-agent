package database

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCacheCloseAfterServerShutdown(t *testing.T) {
	cache := NewCacheManager()
	// The serve command also releases the cache after the server shuts down.
	for range 2 {
		if err := cache.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCacheReadsWhileCountersAdvance(t *testing.T) {
	cache := NewCacheManager()
	t.Cleanup(func() { _ = cache.Close() })
	ctx := context.Background()
	require.NoError(t, cache.Set(ctx, "counter", 0, 0))

	var workers sync.WaitGroup
	workers.Go(func() {
		for range 1000 {
			_, err := cache.Incr(ctx, "counter", 0)
			assert.NoError(t, err)
		}
	})
	workers.Go(func() {
		for range 1000 {
			_, err := cache.Get(ctx, "counter")
			assert.NoError(t, err)
		}
	})
	workers.Wait()

	count, err := cache.Get(ctx, "counter")
	require.NoError(t, err)
	assert.Equal(t, "1000", count)
}
