package embedding

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"math"
)

// Passage is a proposed excerpt of an indexed history chunk.
type Passage struct {
	Parent       Key
	ParentDigest []byte
	Text         string
}

// PassageKey ties a model-specific excerpt to its indexed source chunk.
type PassageKey struct {
	Parent       Key
	ParentDigest []byte
	Digest       []byte
}

type PassageRecord struct {
	Key    PassageKey
	Vector []float32
}

func (s *sqliteStore) PassageVector(ctx context.Context, key PassageKey) ([]float32, error) {
	var blob []byte
	err := s.db.QueryRowContext(ctx, `
  SELECT p.vec FROM history_passage_vectors p
  JOIN document_vectors d ON d.collection='history' AND d.id=p.message_id AND d.part=p.part
  WHERE p.message_id=? AND p.part=? AND p.passage_digest=? AND d.digest=?`,
		key.Parent.ID, key.Parent.Part, key.Digest, key.ParentDigest).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(blob)%4 != 0 {
		return nil, nil
	}
	vec := make([]float32, len(blob)/4)
	for i := range vec {
		vec[i] = math.Float32frombits(binary.LittleEndian.Uint32(blob[i*4:]))
	}
	return vec, nil
}

func (s *sqliteStore) SavePassageVectors(ctx context.Context, records []PassageRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, record := range records {
		key := record.Key
		// The chunk may have been replaced or deleted while the provider was working.
		_, err = tx.ExecContext(ctx, `
   INSERT INTO history_passage_vectors(message_id,part,passage_digest,vec)
   SELECT id,part,?,? FROM document_vectors
   WHERE collection='history' AND id=? AND part=? AND digest=?
   ON CONFLICT(message_id,part,passage_digest) DO UPDATE SET vec=excluded.vec`,
			key.Digest, encodeVector(record.Vector), key.Parent.ID, key.Parent.Part, key.ParentDigest)
		if err != nil {
			return err
		}
	}
	const capacity = 20000
	if _, err = tx.ExecContext(ctx, `
  DELETE FROM history_passage_vectors WHERE rowid < (
   SELECT rowid FROM history_passage_vectors ORDER BY rowid DESC LIMIT 1 OFFSET ?
  )`, capacity-1); err != nil {
		return err
	}
	return tx.Commit()
}

func encodeVector(v []float32) []byte {
	blob := make([]byte, len(v)*4)
	for i, x := range v {
		binary.LittleEndian.PutUint32(blob[i*4:], math.Float32bits(x))
	}
	return blob
}

func (i *index) passageVectors(ctx context.Context, passages []Passage, dimensions int) ([][]float32, error) {
	vectors := make([][]float32, len(passages))
	var missing []int
	var texts []string
	var records []PassageRecord
	for n, passage := range passages {
		key := PassageKey{Parent: passage.Parent, ParentDigest: passage.ParentDigest, Digest: i.client.Digest(passage.Text)}
		vector, err := i.store.PassageVector(ctx, key)
		if err == nil && len(vector) == dimensions {
			vectors[n] = vector
			continue
		}
		missing = append(missing, n)
		texts = append(texts, passage.Text)
		records = append(records, PassageRecord{Key: key})
	}
	if len(missing) == 0 {
		return vectors, nil
	}
	generated, err := i.client.embed(ctx, texts, i.observe)
	if err != nil {
		return nil, err
	}
	for n, originalIndex := range missing {
		if len(generated[n]) != dimensions {
			return nil, errors.New("embedding dimension changed")
		}
		vectors[originalIndex] = generated[n]
		records[n].Vector = generated[n]
	}
	// Excerpt ranking still works if the cache cannot be written.
	_ = i.store.SavePassageVectors(ctx, records)
	return vectors, nil
}
