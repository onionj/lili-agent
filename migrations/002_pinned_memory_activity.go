package migrations

import (
	"context"
	"database/sql"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/memoryindex"
)

type Migration002 struct {
	BaseMigration
}

func init() {
	Register(&Migration002{BaseMigration: BaseMigration{
		Version:     "002",
		Description: "Track chat activity for pinned memory refresh",
	}})
}

func (m *Migration002) Up(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	return memoryindex.EnsureSnapshotSchema(ctx, db)
}

func (m *Migration002) Down(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	_, err := db.ExecContext(ctx, `ALTER TABLE agent_session_memory_snapshots DROP COLUMN last_user_activity_ms`)
	return err
}
