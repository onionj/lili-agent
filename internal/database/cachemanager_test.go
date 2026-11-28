package database

import "testing"

func TestCacheCloseAfterServerShutdown(t *testing.T) {
	cache := NewCacheManager()
	// The serve command also releases the cache after the server shuts down.
	for range 2 {
		if err := cache.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
