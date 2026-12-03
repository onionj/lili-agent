package migrations

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func TestScheduleDestinationUpgradeAndRollback(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec("CREATE TABLE agent_schedules(id INTEGER PRIMARY KEY,chat_id INTEGER,thread_id INTEGER); INSERT INTO agent_schedules VALUES(1,0,0),(2,-100123,72),(3,54321,0)")
	require.NoError(t, err)
	m := Migration008{}
	for range 2 {
		require.NoError(t, m.Up(t.Context(), db, nil))
	}
	for id, want := range []string{"web//", "telegram/-100123/72", "telegram/54321/"} {
		var got string
		require.NoError(t, db.QueryRow("SELECT channel||'/'||destination_chat||'/'||destination_topic FROM agent_schedules WHERE id=?", id+1).Scan(&got))
		require.Equal(t, want, got)
	}
	_, err = db.Exec("INSERT INTO agent_schedules(id,channel) VALUES(4,'future')")
	require.NoError(t, err)
	require.Error(t, m.Down(t.Context(), db, nil))
	_, err = db.Exec("DELETE FROM agent_schedules WHERE channel='future'")
	require.NoError(t, err)
	require.NoError(t, m.Down(t.Context(), db, nil))
	var chat, topic int64
	require.NoError(t, db.QueryRow("SELECT chat_id,thread_id FROM agent_schedules WHERE id=2").Scan(&chat, &topic))
	require.EqualValues(t, -100123, chat)
	require.EqualValues(t, 72, topic)
}
