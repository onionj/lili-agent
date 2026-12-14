package browser

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProfileRowsSeparateAccessFromActivity(t *testing.T) {
	inv := Inventory{
		Profiles: []Profile{{ID: "shared", Sessions: []string{"chat-a", "chat-b"}}},
		Sessions: []ActiveSession{{Session: "_lili_job:1", Source: "chat-b", ProfileID: "shared"}, {Session: "chat-c"}},
		Storage:  []StoredSession{{Session: "@shared", Bytes: 450}, {Session: "chat-a", Bytes: 20}, {Session: "chat-d", Bytes: 300}},
	}
	rows := inv.ProfileRows()
	require.Len(t, rows, 4)
	require.Equal(t, []string{"chat-a", "chat-b"}, rows[0].Sessions)
	require.EqualValues(t, 450, rows[0].Bytes)
	require.Len(t, rows[0].Active, 1)
	require.Equal(t, []string{"chat-c"}, rows[1].Sessions)
	require.Empty(t, rows[2].Sessions)
	require.Equal(t, "chat-a", rows[2].Personal)
	require.Equal(t, []string{"chat-d"}, rows[3].Sessions)
}

func TestProfileGrantsPersistAndAreEndpointScoped(t *testing.T) {
	dir := t.TempDir()
	address := "http://localhost:1234"
	connect := func() (string, string) { return address, testToken }
	c := NewRuntimeClient("", connect, dir)
	ctx := t.Context()
	require.Error(t, c.ChangeProfile(ctx, ProfileChange{Action: "assign", Session: JobPrefix + "1"}))
	require.NoError(t, c.ChangeProfile(ctx, ProfileChange{Action: "assign", Session: "chat-a", Profile: "shared"}))
	require.Error(t, c.ChangeProfile(ctx, ProfileChange{Action: "assign", Session: "chat-b", Profile: "shared"}))
	p := newPinchTab(connect, dir)
	require.NoError(t, p.ready(ctx))
	require.Equal(t, "@shared", p.catalog.key("chat-a"))
	address = "http://localhost:4321"
	require.NoError(t, p.ready(ctx))
	require.Equal(t, "chat-a", p.catalog.key("chat-a"))
}
