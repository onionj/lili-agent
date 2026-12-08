package embedding

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPassageScoresReuseVectorsAcrossReopen(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,0]}]}`))
	}))
	defer server.Close()
	ctx := t.Context()
	dir := t.TempDir()
	client := Client{BaseURL: server.URL, Model: "test"}
	key := Key{ID: "message"}
	parent := client.Digest("parent chunk")
	for run := range 3 {
		idx, err := openIndex(ctx, SQLite(dir), client, nil)
		require.NoError(t, err)
		if run != 1 {
			require.NoError(t, idx.store.Upsert(ctx, History, []Record{{Key: key, Digest: parent, Vector: []float32{1, 0}}}))
		}
		svc := &Service{active: idx, sources: Sources{History: true}}
		scores, err := svc.ScorePassages(ctx, client, []float32{1, 0}, []Passage{{Parent: key, ParentDigest: parent, Text: "relevant sentence"}})
		require.NoError(t, err)
		require.Equal(t, []float64{1}, scores)
		if run == 1 {
			require.NoError(t, idx.store.Delete(ctx, History, key))
		}
		require.NoError(t, idx.store.Close())
		if run < 2 {
			require.EqualValues(t, 1, requests.Load())
		}
	}
	require.EqualValues(t, 2, requests.Load())
}
