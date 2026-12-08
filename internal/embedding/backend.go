package embedding

import (
	"context"
	"slices"
)

const DefaultBackend = "sqlite"

// Backend owns its index lifecycle, including any schema upgrades performed on open.
type Backend interface {
	ID() string
	Name() string
	Open(dataDir string) OpenStore
	Inspect(ctx context.Context, dataDir string) (SchemaStatus, error)
	// Stats inspects persisted vector counts without creating or migrating the index.
	Stats(ctx context.Context, dataDir string, fingerprint []byte) (StoreStats, error)
	ReadDigests(ctx context.Context, dataDir string, kind Collection) (map[Key]string, error)
}

var backends = []Backend{sqliteBackend{}}

func Backends() []Backend { return slices.Clone(backends) }

func LookupBackend(id string) (Backend, bool) {
	for _, b := range backends {
		if b.ID() == id {
			return b, true
		}
	}
	return nil, false
}

// StoreStats counts stored vectors, including individual chunks of the same document.
type StoreStats struct {
	Exists  bool
	Vectors map[Collection]int64
}

func (s StoreStats) Total() int64 {
	var total int64
	for _, count := range s.Vectors {
		total += count
	}
	return total
}
