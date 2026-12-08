package embedding

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func TestFactIndexIncrementalAndProviderFailure(t *testing.T) {
	var embedded atomic.Int64
	var offline atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			w.WriteHeader(503)
			return
		}
		var in struct{ Input []string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			w.WriteHeader(400)
			return
		}
		type point struct {
			Index  int       `json:"index"`
			Vector []float32 `json:"embedding"`
		}
		var data []point
		for i, s := range in.Input {
			embedded.Add(1)
			v := []float32{1, 0}
			if s == "lamp" {
				v = []float32{0, 1}
			}
			data = append([]point{{i, v}}, data...)
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer srv.Close()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "main.db"))
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec("CREATE TABLE agent_memories(id TEXT PRIMARY KEY,content TEXT); INSERT INTO agent_memories VALUES ('a','باغ'),('b','lamp')")
	require.NoError(t, err)
	client := Client{BaseURL: srv.URL, Model: "demo"}
	idx, err := openIndex(t.Context(), SQLite(t.TempDir()), client, nil)
	require.NoError(t, err)
	defer idx.store.Close()
	require.NoError(t, idx.reconcile(t.Context(), Facts, "", scanDocuments(db, Facts, "")))
	require.EqualValues(t, 2, embedded.Load())
	require.NoError(t, idx.reconcile(t.Context(), Facts, "", scanDocuments(db, Facts, "")))
	require.EqualValues(t, 2, embedded.Load())
	got, _, err := idx.search(t.Context(), Filter{Collection: Facts}, "garden", 1)
	require.NoError(t, err)
	require.Equal(t, "a", got[0].ID)
	_, err = db.Exec("UPDATE agent_memories SET content='چراغ' WHERE id='b'; DELETE FROM agent_memories WHERE id='a'")
	require.NoError(t, err)
	require.NoError(t, idx.reconcile(t.Context(), Facts, "", scanDocuments(db, Facts, "")))
	require.EqualValues(t, 4, embedded.Load())
	got, _, err = idx.search(t.Context(), Filter{Collection: Facts}, "garden", 2)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "b", got[0].ID)
	// Switching models must refresh even unchanged facts, exactly once.
	previous := embedded.Load()
	oldDigest := idx.client.Digest("چراغ")
	idx.client.Model = "other"
	require.NoError(t, idx.reconcile(t.Context(), Facts, "", scanDocuments(db, Facts, "")))
	require.NoError(t, idx.reconcile(t.Context(), Facts, "", scanDocuments(db, Facts, "")))
	require.Equal(t, previous+1, embedded.Load())
	for _, test := range []struct {
		digest []byte
		want   bool
	}{{oldDigest, false}, {idx.client.Digest("چراغ"), true}} {
		known, err := idx.store.Digests(t.Context(), Facts, "b")
		require.NoError(t, err)
		require.Equal(t, test.want, known[Key{ID: "b"}] == string(test.digest))
	}
	offline.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, _, err = idx.search(ctx, Filter{Collection: Facts}, "garden", 1)
	require.Error(t, err)
}

func TestWorkerRepairsAllEnabledCollectionsAfterOutage(t *testing.T) {
	var offline atomic.Bool
	offline.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			w.WriteHeader(503)
			return
		}
		var in struct{ Input []string }
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			w.WriteHeader(400)
			return
		}
		data := make([]map[string]any, len(in.Input))
		for i := range in.Input {
			data[i] = map[string]any{"index": i, "embedding": []int{1, 0}}
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer srv.Close()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "main.db"))
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec("CREATE TABLE agent_memories(id TEXT PRIMARY KEY,content TEXT);CREATE TABLE agent_chat_messages(id TEXT PRIMARY KEY,session_id TEXT,role TEXT,content TEXT,files TEXT,tool_calls TEXT)")
	require.NoError(t, err)
	service := NewService(db, t.TempDir(), nil)
	defer service.Close()
	service.retryDelay = 20 * time.Millisecond
	service.SkillDocuments = func(_ context.Context, yield func(Document) error) error {
		return yield(Document{ID: "guide", Text: "یک راهنما"})
	}
	service.Configure(true, DefaultBackend, Client{BaseURL: srv.URL, Model: "test"}, Sources{History: true, Skills: true})
	require.Eventually(t, func() bool { return service.Status() == "unavailable" }, time.Second, 5*time.Millisecond)
	_, err = db.Exec("INSERT INTO agent_memories VALUES ('fact-id','یک فکت'); INSERT INTO agent_chat_messages VALUES ('chat-id','session','user','گفتگو','','')")
	require.NoError(t, err)
	offline.Store(false)
	require.Eventually(t, func() bool { return service.Status() == "ready" }, 3*time.Second, 10*time.Millisecond)
	report := service.IndexStatus(t.Context())
	require.Equal(t, "ready", report.State)
	require.Equal(t, "test", report.Model)
	require.NotNil(t, report.Storage)
	require.True(t, report.Storage.Exists)
	require.Equal(t, map[Collection]int64{Facts: 1, Skills: 1, History: 1}, report.Storage.Vectors)

	require.Eventually(t, func() bool {
		coverage := service.IndexStatus(t.Context()).Coverage
		return coverage != nil && coverage.Total == 3 && coverage.Pending == 0
	}, time.Second, 10*time.Millisecond)

	for kind, id := range map[Collection]string{Facts: "fact-id", Skills: "guide", History: "chat-id"} {
		hits, _, err := service.Search(t.Context(), Filter{Collection: kind}, "query", 5)
		require.NoError(t, err)
		require.Len(t, hits, 1)
		require.Equal(t, id, hits[0].ID)
	}
}

func TestRateLimitedIndexResumesMissingBatch(t *testing.T) {
	var attempts, probes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Input []string }
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			w.WriteHeader(400)
			return
		}
		if len(in.Input) == 1 && in.Input[0] == "connection test" {
			probes.Add(1)
		} else if attempts.Add(1) == 2 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		var data []map[string]any
		for i := range in.Input {
			data = append(data, map[string]any{"index": i, "embedding": []int{1, 1}})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer srv.Close()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "main.db"))
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec("CREATE TABLE agent_memories(id TEXT PRIMARY KEY,content TEXT); WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<20) INSERT INTO agent_memories SELECT i, 'fact '||i FROM n")
	require.NoError(t, err)
	svc := NewService(db, t.TempDir(), nil)
	defer svc.Close()
	svc.retryDelay = 10 * time.Millisecond
	svc.Configure(true, DefaultBackend, Client{BaseURL: srv.URL, Model: "test"}, Sources{})
	require.Eventually(t, func() bool { return svc.Status() == "rate_limited" }, time.Second, 5*time.Millisecond)
	report := svc.IndexStatus(t.Context())
	require.True(t, time.Until(report.RetryAt) > 500*time.Millisecond)
	require.Equal(t, int64(16), report.Storage.Vectors[Facts])
	coverage, err := svc.measureCoverage(t.Context(), DefaultBackend, Client{BaseURL: srv.URL, Model: "test"}, Sources{})
	require.NoError(t, err)
	require.Equal(t, 20, coverage.Total)
	require.Equal(t, 4, coverage.Pending)
	require.Equal(t, 20.0, coverage.PendingPercent())
	other, err := svc.measureCoverage(t.Context(), DefaultBackend, Client{BaseURL: srv.URL, Model: "changed"}, Sources{})
	require.NoError(t, err)
	require.Equal(t, 20, other.Pending)
	svc.Changed(Facts, "1")
	require.Never(t, func() bool { return attempts.Load() > 2 }, 100*time.Millisecond, 5*time.Millisecond)
	require.Eventually(t, func() bool { return svc.Status() == "ready" }, 3*time.Second, 5*time.Millisecond)
	require.Equal(t, int32(1), probes.Load())
	require.Equal(t, int32(3), attempts.Load())
	require.Equal(t, int64(20), svc.IndexStatus(t.Context()).Storage.Vectors[Facts])
}

func TestRateLimitBackoffUsesProviderDelayAsFloor(t *testing.T) {
	svc := NewService(nil, t.TempDir(), nil)
	for _, want := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute} {
		require.True(t, svc.pauseOnRateLimit(HTTPStatusError{Status: http.StatusTooManyRequests}))
		require.Equal(t, want, svc.rateBackoff)
	}
	require.True(t, svc.pauseOnRateLimit(HTTPStatusError{Status: http.StatusTooManyRequests, RetryAfter: time.Hour}))
	require.WithinDuration(t, time.Now().Add(time.Hour), svc.retryAt, time.Second)
	require.False(t, svc.pauseOnRateLimit(HTTPStatusError{Status: http.StatusForbidden}))
}

func TestSearchWaitsForSlowEmbedding(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2100 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,0]}]}`))
	}))
	defer srv.Close()
	idx, err := openIndex(t.Context(), SQLite(t.TempDir()), Client{BaseURL: srv.URL, Model: "slow"}, nil)
	require.NoError(t, err)
	defer idx.store.Close()
	svc := &Service{active: idx}
	_, _, err = svc.Search(t.Context(), Filter{Collection: Facts}, "query", 1)
	require.NoError(t, err)
}
