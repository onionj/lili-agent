package embedding

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"strings"

	"github.com/onionj/lili-agent/internal/historyindex"
)

type Hit struct {
	Key
	Digest []byte
	Score  float64
}
type index struct {
	store   VectorStore
	client  Client
	observe UsageObserver
}

func openIndex(ctx context.Context, open OpenStore, c Client, observe UsageObserver) (*index, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	store, err := open(ctx)
	if err != nil {
		return nil, err
	}
	if err := store.SelectModel(ctx, c.Digest("")); err != nil {
		store.Close()
		return nil, err
	}
	return &index{store: store, client: c, observe: observe}, nil
}

func (c Client) Digest(content string) []byte {
	sum := sha256.Sum256([]byte(c.BaseURL + "\x00" + c.Model + "\x00" + content))
	return sum[:]
}

type Document struct{ ID, Session, Text string }
type VisitDocuments func(context.Context, func(Document) error) error

// scanDocuments closes SQLite rows before yielding a page for remote embedding.
func scanDocuments(db *sql.DB, kind Collection, id string) VisitDocuments {
	return func(ctx context.Context, yield func(Document) error) error {
		query := "SELECT id,'',content FROM agent_memories WHERE "
		if kind == History {
			query = "SELECT id,session_id,content FROM agent_chat_messages WHERE " + historyindex.Visible("") + " AND trim(content)<>'' AND "
		}
		op := "id>? ORDER BY id LIMIT 32"
		after := ""
		if id != "" {
			op = "id=?"
			after = id
		}
		for {
			rows, err := db.QueryContext(ctx, query+op, after)
			if err != nil {
				return err
			}
			var page []Document
			for rows.Next() {
				var d Document
				if err := rows.Scan(&d.ID, &d.Session, &d.Text); err != nil {
					rows.Close()
					return err
				}
				page = append(page, d)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return err
			}
			for _, d := range page {
				if err := yield(d); err != nil {
					return err
				}
			}
			if id != "" || len(page) < 32 {
				return nil
			}
			after = page[len(page)-1].ID
		}
	}
}

// HistoryChunkSize is in Unicode code points. Search hydrates the exact same slice from SQLite.
const HistoryChunkSize = 768

// reconcile only requests changed vectors. A completed full scan also removes obsolete entries.
func (i *index) reconcile(ctx context.Context, kind Collection, id string, scan VisitDocuments) error {
	known, err := i.store.Digests(ctx, kind, id)
	if err != nil {
		return err
	}
	var pending []Record
	var texts []string
	flush := func() error {
		if len(texts) == 0 {
			return nil
		}
		vectors, err := i.client.embed(ctx, texts, i.observe)
		if err != nil {
			return err
		}
		for n := range pending {
			pending[n].Vector = vectors[n]
		}
		err = i.store.Upsert(ctx, kind, pending)
		pending = nil
		texts = nil
		return err
	}
	err = scan(ctx, func(d Document) error {
		add := func(part int, text string) error {
			k := Key{ID: d.ID, Part: part}
			digest := i.client.Digest(text)
			current := known[k] == string(digest)
			delete(known, k)
			if current {
				return nil
			}
			pending = append(pending, Record{Key: k, Session: d.Session, Digest: digest})
			texts = append(texts, text)
			if len(texts) >= 16 {
				return flush()
			}
			return nil
		}
		return d.visitParts(kind, add)
	})
	if err != nil {
		return err
	}
	if err = flush(); err != nil {
		return err
	}
	for k := range known {
		if err = i.store.Delete(ctx, kind, k); err != nil {
			return err
		}
	}
	return nil
}
func (i *index) search(ctx context.Context, filter Filter, query string, limit int) ([]Hit, []float32, error) {
	if limit <= 0 {
		return nil, nil, nil
	}
	vectors, err := i.client.embed(ctx, []string{query}, i.observe)
	if err != nil {
		return nil, nil, err
	}
	hits, err := i.store.Nearest(ctx, filter, vectors[0], limit)
	return hits, vectors[0], err
}

func (d Document) visitParts(kind Collection, add func(int, string) error) error {
	if kind != History {
		return add(0, d.Text)
	}
	characters := []rune(d.Text)
	for start := 0; start < len(characters); start += HistoryChunkSize {
		text := string(characters[start:min(start+HistoryChunkSize, len(characters))])
		if strings.TrimSpace(text) != "" {
			if err := add(start/HistoryChunkSize, text); err != nil {
				return err
			}
		}
	}
	return nil
}
