package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/onionj/lili-agent/internal/embedding"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func TestMemoryLengthLimit(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	m, err := NewMemoryManager(db)
	require.NoError(t, err)
	exact := strings.Repeat("ژ", 180)
	it, err := m.SaveNew(ctx, exact)
	require.NoError(t, err)
	require.Equal(t, exact, it.Content)
	require.Error(t, m.Save(ctx, exact+"ژ"))
	require.Error(t, m.Update(ctx, it.ID, exact+"ژ"))
	got, err := m.List(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, []string{exact}, got)
}

func TestSessionFactSnapshots(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "facts.sqlite")
	open := func() (*MemoryManager, *sql.DB) {
		db, err := sql.Open("sqlite", path)
		require.NoError(t, err)
		manager, err := NewMemoryManager(db)
		require.NoError(t, err)
		return manager, db
	}
	m, db := open()
	_, err := m.FreezeSessionFacts(ctx, "empty")
	require.NoError(t, err)
	item, err := m.SaveNew(ctx, "رنگ كِيف سبز است")
	require.NoError(t, err)
	require.NoError(t, m.SetPinned(ctx, item.ID, true))
	emptyAtNextTurn, err := m.FreezeSessionFacts(ctx, "empty")
	require.NoError(t, err)
	require.Empty(t, emptyAtNextTurn)
	preview, err := m.PreviewSessionFacts(ctx, "first")
	require.NoError(t, err)
	require.Equal(t, []string{item.Content}, preview)
	require.NoError(t, m.Update(ctx, item.ID, "رنگ كِيف آبی است"))
	require.NoError(t, m.Save(ctx, "کیف کوچک است"))
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			facts, err := m.FreezeSessionFacts(ctx, "first")
			if err != nil || len(facts) != 1 || facts[0] != "رنگ كِيف آبی است" {
				t.Errorf("first turn snapshot = %q, %v", facts, err)
			}
		})
	}
	group.Wait()
	require.NoError(t, m.Delete(ctx, item.ID))
	require.NoError(t, db.Close())
	m, db = open()
	defer db.Close()
	resumed, err := m.FreezeSessionFacts(ctx, "first")
	require.NoError(t, err)
	require.Equal(t, []string{"رنگ كِيف آبی است"}, resumed)
	empty, err := m.FreezeSessionFacts(ctx, "empty")
	require.NoError(t, err)
	require.Empty(t, empty)
}

func TestLegacySnapshotKeepsRecentUserActivity(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`CREATE TABLE agent_session_memory_snapshots(session_id TEXT PRIMARY KEY, facts TEXT NOT NULL);
		CREATE TABLE agent_chat_messages(session_id TEXT NOT NULL, role TEXT NOT NULL, created_at DATETIME NOT NULL);
		INSERT INTO agent_session_memory_snapshots VALUES('recent', '["Legacy pinned preference"]'), ('inactive', '["Legacy pinned preference"]')`)
	require.NoError(t, err)
	now := time.Now().UTC().Truncate(time.Second)
	_, err = db.Exec(`INSERT INTO agent_chat_messages VALUES ('recent','user',?), ('inactive','user',?), ('inactive','assistant',?)`,
		now.Add(-5*time.Minute), now.Add(-2*time.Hour), now)
	require.NoError(t, err)
	m, err := NewMemoryManager(db)
	require.NoError(t, err)
	for _, session := range []string{"recent", "inactive"} {
		facts, err := m.FrozenSessionFacts(ctx, session)
		require.NoError(t, err)
		require.Equal(t, []string{"Legacy pinned preference"}, facts)
	}
	pin, err := m.SaveNew(ctx, "New pinned preference")
	require.NoError(t, err)
	require.NoError(t, m.SetPinned(ctx, pin.ID, true))
	facts, err := m.SessionFactsForTurn(ctx, "recent", now.Add(-time.Hour))
	require.NoError(t, err)
	require.Equal(t, []string{"Legacy pinned preference"}, facts)
	facts, err = m.SessionFactsForTurn(ctx, "inactive", now.Add(-time.Hour))
	require.NoError(t, err)
	require.Equal(t, []string{"New pinned preference"}, facts)
}

func TestLegacyFactsRemainSearchable(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec("CREATE TABLE agent_memories(id TEXT PRIMARY KEY, content TEXT NOT NULL, created_at DATETIME NOT NULL); INSERT INTO agent_memories VALUES('old', 'رنگ كِيف سبز است', CURRENT_TIMESTAMP)")
	require.NoError(t, err)
	m, err := NewMemoryManager(db)
	require.NoError(t, err)
	got, err := m.Search(ctx, "کیف")
	require.NoError(t, err)
	require.Equal(t, []string{"رنگ كِيف سبز است"}, got)
}

func TestSearchNormalizesArabicAndExcludesUnrelatedPins(t *testing.T) {
	ctx := scheduler.WithSession(context.Background(), "current")
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	m, err := NewMemoryManager(db)
	require.NoError(t, err)
	local, err := m.SaveNew(ctx, "مقدار كُليد ۱۲۳ است")
	require.NoError(t, err)
	other, err := m.SaveNew(context.Background(), "کلید 123 جایگزین")
	require.NoError(t, err)
	pin, err := m.SaveNew(ctx, "Pinned but unrelated")
	require.NoError(t, err)
	require.NoError(t, m.SetPinned(ctx, pin.ID, true))
	got, err := m.Search(ctx, "کلید 123")
	require.NoError(t, err)
	require.Equal(t, []string{local.Content, other.Content}, got)
}

func TestHighImportanceCharacterBudget(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	m, err := NewMemoryManager(db)
	require.NoError(t, err)
	const budget = 4000
	for i := 0; i < budget/180; i++ {
		item, err := m.SaveNew(ctx, fmt.Sprintf("%03d", i)+strings.Repeat("😀", 177))
		require.NoError(t, err)
		require.NoError(t, m.SetPinned(ctx, item.ID, true))
	}
	last, err := m.SaveNew(ctx, strings.Repeat("ژ", budget%180))
	require.NoError(t, err)
	require.NoError(t, m.SetPinned(ctx, last.ID, true))
	require.NoError(t, m.SetPinned(ctx, last.ID, true))
	extra, err := m.SaveNew(ctx, "a")
	require.NoError(t, err)
	require.ErrorIs(t, m.SetPinned(ctx, extra.ID, true), ErrPinLimit)
	require.ErrorIs(t, m.Update(ctx, last.ID, last.Content+"a"), ErrPinLimit)
	item, err := m.Item(ctx, last.ID)
	require.NoError(t, err)
	require.Equal(t, last.Content, item.Content)
	require.NoError(t, m.SetPinned(ctx, last.ID, false))
	require.NoError(t, m.SetPinned(ctx, extra.ID, true))
}

func TestToolCanPageThroughAllFacts(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	m, err := NewMemoryManager(db)
	require.NoError(t, err)
	tool := NewMemoryTool(m)
	for i := 0; i < 37; i++ {
		require.NoError(t, m.Save(ctx, fmt.Sprintf("fact %d", i)))
	}
	seen := map[string]bool{}
	args := json.RawMessage(`{"action":"list"}`)
	for i := 0; i < 37; i++ {
		result, err := tool.Execute(ctx, args)
		require.NoError(t, err)
		page := result.(memoryPage)
		for _, entry := range page.Items {
			require.False(t, seen[entry.ID])
			seen[entry.ID] = true
		}
		if page.NextCursor == "" {
			break
		}
		args = json.RawMessage(fmt.Sprintf(`{"action":"list","cursor":%q}`, page.NextCursor))
	}
	require.Len(t, seen, 37)
}

func TestConfiguredPinnedMemoryLimit(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	memory, err := NewMemoryManager(db)
	require.NoError(t, err)
	store, err := settings.NewStore(db, nil)
	require.NoError(t, err)
	st := store.Get()
	require.Equal(t, 4000, st.PinnedMemoryChars)
	st.PinnedMemoryChars = 2
	require.NoError(t, store.Update(ctx, st))
	pin, err := memory.SaveNew(ctx, "آب")
	require.NoError(t, err)
	require.NoError(t, memory.SetPinned(ctx, pin.ID, true))
	extra, err := memory.SaveNew(ctx, "ژ")
	require.NoError(t, err)
	require.ErrorIs(t, memory.SetPinned(ctx, extra.ID, true), ErrPinLimit)
	require.ErrorIs(t, memory.Update(ctx, pin.ID, "آبی"), ErrPinLimit)

	st.PinnedMemoryChars = 1
	require.ErrorIs(t, store.Update(ctx, st), settings.ErrPinnedMemoryInUse)
	reopened, err := settings.NewStore(db, nil)
	require.NoError(t, err)
	require.Equal(t, 2, reopened.Get().PinnedMemoryChars)

	st.PinnedMemoryChars = 3
	require.NoError(t, store.Update(ctx, st))
	require.NoError(t, memory.SetPinned(ctx, extra.ID, true))
}

func TestMemoryToolOldNameAndFirstPage(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	m, err := NewMemoryManager(db)
	require.NoError(t, err)
	require.NoError(t, m.Save(t.Context(), "first fact"))
	r := NewRegistry()
	r.Register(NewMemoryTool(m))
	require.Equal(t, "manage_memory", r.Definitions()[0].Function.Name)
	require.Len(t, r.Definitions(), 1)
	for _, name := range []string{"save_memory", "manage_memory"} {
		for _, args := range []string{`{"action":"list","cursor":""}`, `{"action":"list","before":1,"fact":"","id":"","query":""}`} {
			got, err := r.Execute(t.Context(), name, json.RawMessage(args))
			require.NoError(t, err)
			require.Len(t, got.(memoryPage).Items, 1, "%s %s", name, args)
		}
	}
}

func TestHybridFactSearchSurvivesOptionalServiceFailure(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "main.db"))
	require.NoError(t, err)
	defer db.Close()
	m, err := NewMemoryManager(db)
	require.NoError(t, err)
	svc := embedding.NewService(db, dir, nil)
	defer svc.Close()
	m.SetVectorSearch(svc)
	require.NoError(t, m.Save(t.Context(), "چراغ سبز"))
	require.NoFileExists(t, filepath.Join(dir, "vectors.sqlite"))
	var offline atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			w.WriteHeader(503)
			return
		}
		fmt.Fprint(w, `{"data":[{"index":0,"embedding":[1,0]}]}`)
	}))
	defer srv.Close()
	svc.Configure(true, embedding.DefaultBackend, embedding.Client{BaseURL: srv.URL, Model: "test"}, embedding.Sources{})
	require.Eventually(t, func() bool { return svc.Status() == "ready" }, 3*time.Second, 10*time.Millisecond)
	results, err := m.SearchItems(t.Context(), "green light")
	require.NoError(t, err)
	require.Len(t, results, 1)
	offline.Store(true)
	results, err = m.SearchItems(t.Context(), "چراغ")
	require.NoError(t, err)
	require.Len(t, results, 1)
	err = m.Update(t.Context(), results[0].ID, "سیب")
	require.NoError(t, err)
	require.Eventually(t, func() bool { return svc.Status() == "unavailable" }, 3*time.Second, 10*time.Millisecond)
	results, err = m.SearchItems(t.Context(), "سیب")
	require.NoError(t, err)
	require.Len(t, results, 1)
	svc.Configure(false, embedding.DefaultBackend, embedding.Client{}, embedding.Sources{})
	require.Equal(t, "off", svc.Status())
}

func TestSearchPagesReturnCompactFactsWithoutRepeats(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	m, err := NewMemoryManager(db)
	require.NoError(t, err)
	tool := NewMemoryTool(m)
	for i := range 8 {
		require.NoError(t, m.Save(ctx, fmt.Sprintf("orchard tree %d", i)))
	}
	run := func(cursor string) map[string]any {
		args, _ := json.Marshal(map[string]string{"action": "search", "query": "orchard", "cursor": cursor})
		v, err := tool.Execute(ctx, args)
		require.NoError(t, err)
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		var page map[string]any
		require.NoError(t, json.Unmarshal(raw, &page))
		return page
	}
	first := run("")
	require.Len(t, first["items"], 5)
	second := run(first["next_cursor"].(string))
	require.Len(t, second["items"], 3)
	require.NotContains(t, second, "next_cursor")
	seen := map[string]bool{}
	for _, p := range []map[string]any{first, second} {
		for _, v := range p["items"].([]any) {
			item := v.(map[string]any)
			id := item["id"].(string)
			require.False(t, seen[id])
			seen[id] = true
			require.Contains(t, item, "created_at")
		}
	}
}
