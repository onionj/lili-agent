package tools

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/stretchr/testify/require"
)

func TestReviewAddKeepsExistingFactAndPin(t *testing.T) {
	ctx := scheduler.WithSession(t.Context(), "origin")
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	m, err := NewMemoryManager(db)
	require.NoError(t, err)
	existing, err := m.SaveNew(ctx, "Use  PostgreSQL")
	require.NoError(t, err)

	duplicate, err := m.ReviewAdd(ctx, "use postgresql", true)
	require.NoError(t, err)
	require.Nil(t, duplicate)
	item, err := m.Item(ctx, existing.ID)
	require.NoError(t, err)
	require.False(t, item.Pinned)
	require.Equal(t, existing.Content, item.Content)
}

func TestReviewAddPinsWithinBudgetWithoutChangingFrozenSessions(t *testing.T) {
	ctx := scheduler.WithSession(t.Context(), "origin")
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	m, err := NewMemoryManager(db)
	require.NoError(t, err)
	store, err := settings.NewStore(db, nil)
	require.NoError(t, err)
	st := store.Get()
	st.PinnedMemoryChars = 2
	require.NoError(t, store.Update(ctx, st))
	frozen, err := m.FreezeSessionFacts(ctx, "already open")
	require.NoError(t, err)
	require.Empty(t, frozen)

	pin, err := m.ReviewAdd(ctx, "آب", true)
	require.NoError(t, err)
	require.True(t, pin.Pinned)
	require.Equal(t, "origin", pin.SourceSession)
	_, err = m.ReviewAdd(ctx, "هوا", true)
	require.ErrorIs(t, err, ErrPinLimit)
	items, err := m.ListItems(ctx, 10)
	require.NoError(t, err)
	require.Len(t, items, 1)
	frozen, err = m.FreezeSessionFacts(ctx, "already open")
	require.NoError(t, err)
	require.Empty(t, frozen)
	fresh, err := m.FreezeSessionFacts(ctx, "new chat")
	require.NoError(t, err)
	require.Equal(t, []string{"آب"}, fresh)
}

func TestReviewMemoryUpdateIsDurableAndVisibleAcrossSessions(t *testing.T) {
	origin := scheduler.WithSession(t.Context(), "origin")
	other := scheduler.WithSession(t.Context(), "other")
	path := filepath.Join(t.TempDir(), "memory.sqlite")
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	m, err := NewMemoryManager(db)
	require.NoError(t, err)
	item, err := m.SaveNew(origin, "Prefers SQLite")
	require.NoError(t, err)
	pinned := true
	changed, err := m.ReviewUpdate(other, *item, "Prefers PostgreSQL", &pinned)
	require.NoError(t, err)
	require.True(t, changed)
	require.NoError(t, db.Close())

	reopened, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	m, err = NewMemoryManager(reopened)
	require.NoError(t, err)
	active, err := m.Item(other, item.ID)
	require.NoError(t, err)
	require.Equal(t, "Prefers PostgreSQL", active.Content)
	require.True(t, active.Pinned)
	matches, err := m.Search(origin, "PostgreSQL")
	require.NoError(t, err)
	require.Equal(t, []string{"Prefers PostgreSQL"}, matches)
	matches, err = m.Search(other, "SQLite")
	require.NoError(t, err)
	require.Empty(t, matches)

	pinned = false
	changed, err = m.ReviewUpdate(origin, active, "", &pinned)
	require.NoError(t, err)
	require.True(t, changed)
	unpinned, err := m.Item(other, item.ID)
	require.NoError(t, err)
	require.False(t, unpinned.Pinned)
	require.Equal(t, active.Content, unpinned.Content)
}

func TestReviewMemoryRejectsStalePinState(t *testing.T) {
	ctx := scheduler.WithSession(t.Context(), "origin")
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	m, err := NewMemoryManager(db)
	require.NoError(t, err)
	item, err := m.SaveNew(ctx, "Prefers SQLite")
	require.NoError(t, err)
	require.NoError(t, m.SetPinned(ctx, item.ID, true))
	changed, err := m.ReviewUpdate(ctx, *item, "Prefers PostgreSQL", nil)
	require.ErrorIs(t, err, ErrReviewMemoryChanged)
	require.False(t, changed)
	active, err := m.Item(ctx, item.ID)
	require.NoError(t, err)
	require.Equal(t, item.Content, active.Content)
	require.True(t, active.Pinned)
}

func TestReviewMemoryRejectsDuplicateAndRollsBackPin(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	m, err := NewMemoryManager(db)
	require.NoError(t, err)
	item, err := m.SaveNew(ctx, "Prefers SQLite")
	require.NoError(t, err)
	_, err = m.SaveNew(ctx, "Prefers PostgreSQL")
	require.NoError(t, err)
	pinned := true
	changed, err := m.ReviewUpdate(ctx, *item, "prefers  PostgreSQL", &pinned)
	require.ErrorIs(t, err, ErrReviewMemoryDuplicate)
	require.False(t, changed)
	active, err := m.Item(ctx, item.ID)
	require.NoError(t, err)
	require.Equal(t, item.Content, active.Content)
	require.False(t, active.Pinned)
}
