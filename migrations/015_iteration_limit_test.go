package migrations

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func TestRaiseLegacyIterationLimits(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, `CREATE TABLE agent_settings (
		key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	INSERT INTO agent_settings(key, value) VALUES ('max_history_turns', '30');`)
	require.NoError(t, err)
	migration := &Migration015{}
	require.NoError(t, migration.Up(ctx, db, nil))
	var count int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM agent_settings").Scan(&count))
	require.Equal(t, 1, count, "fresh installs can still use an explicit environment override")

	for _, tc := range []struct{ old, want string }{
		{"30", "1000"}, {"100", "1000"}, {"999", "1000"},
		{"0", "0"}, {"1000", "1000"}, {"5000", "5000"}, {"bad", "bad"},
	} {
		t.Run(tc.old, func(t *testing.T) {
			_, err := db.ExecContext(ctx, "INSERT OR REPLACE INTO agent_settings(key, value) VALUES ('max_tool_iterations', ?)", tc.old)
			require.NoError(t, err)
			for range 2 {
				require.NoError(t, migration.Up(ctx, db, nil))
			}
			var got string
			require.NoError(t, db.QueryRowContext(ctx, "SELECT value FROM agent_settings WHERE key = 'max_tool_iterations'").Scan(&got))
			require.Equal(t, tc.want, got)
			require.NoError(t, db.QueryRowContext(ctx, "SELECT value FROM agent_settings WHERE key = 'max_history_turns'").Scan(&got))
			require.Equal(t, "30", got)
		})
	}
}
