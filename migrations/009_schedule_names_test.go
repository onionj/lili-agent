package migrations

import (
	"database/sql"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func TestScheduleNamesMigrationPreservesJobsAndMakesNamesUnique(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec(`
		CREATE TABLE agent_schedules (
			id TEXT PRIMARY KEY, created_at INTEGER, name TEXT NOT NULL DEFAULT '',
			task_prompt TEXT, mode TEXT, status TEXT
		);
		INSERT INTO agent_schedules VALUES
			('one', 1, 'Nightly Digest', 'first prompt', 'task', 'active'),
			('two', 2, 'NIGHTLY__DIGEST', 'second prompt', 'task', 'paused'),
			('three', 3, '', 'گزارش روزانه', 'reminder', 'active'),
			('four', 4, '', 'bash: printf fixture', 'task', 'completed');
	`)
	require.NoError(t, err)

	migration := &Migration009{}
	for range 2 {
		require.NoError(t, migration.Up(t.Context(), db, &envs.Env{}))
	}

	rows, err := db.Query("SELECT name, status FROM agent_schedules ORDER BY created_at")
	require.NoError(t, err)
	defer rows.Close()
	var records []string
	for rows.Next() {
		var name, status string
		require.NoError(t, rows.Scan(&name, &status))
		records = append(records, name+"/"+status)
	}
	require.NoError(t, rows.Err())
	require.Equal(t, []string{
		"nightly-digest/active", "nightly-digest-2/paused", "گزارش-روزانه/active", "schedule/completed",
	}, records)

	_, err = db.Exec("UPDATE agent_schedules SET name = 'nightly-digest' WHERE id = 'two'")
	require.ErrorContains(t, err, "UNIQUE constraint")
}
