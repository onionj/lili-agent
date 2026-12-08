package embedding

import "context"

type OpenStore func(context.Context) (VectorStore, error)

type Collection string

const (
	Facts   Collection = "fact"
	Skills  Collection = "skill"
	History Collection = "history"
)

type Key struct {
	ID   string
	Part int
}
type Filter struct {
	Collection         Collection
	Session, ExcludeID string
}
type VectorStore interface {
	// SelectModel atomically clears derived vectors when the persisted identity differs.
	SelectModel(context.Context, []byte) error
	Digests(context.Context, Collection, string) (map[Key]string, error)
	Upsert(context.Context, Collection, []Record) error
	Delete(context.Context, Collection, Key) error
	Nearest(context.Context, Filter, []float32, int) ([]Hit, error)
	PassageVector(context.Context, PassageKey) ([]float32, error)
	SavePassageVectors(context.Context, []PassageRecord) error
	Close() error
}
type Record struct {
	Key
	Session string
	Digest  []byte
	Vector  []float32
}
