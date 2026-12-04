package migrations

import (
	"context"
	"database/sql"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/scheduler/jobname"
)

type Migration009 struct{ BaseMigration }

func init() {
	Register(&Migration009{BaseMigration{Version: "009", Description: "Assign unique names to scheduled tasks and reminders"}})
}

func (*Migration009) Up(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var indexed bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_index_list('agent_schedules') WHERE name='agent_schedules_name_unique')").Scan(&indexed); err != nil || indexed {
		return err
	}
	var hasName bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('agent_schedules') WHERE name='name')").Scan(&hasName); err != nil {
		return err
	}
	if !hasName {
		if _, err := tx.ExecContext(ctx, "ALTER TABLE agent_schedules ADD COLUMN name TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}

	rows, err := tx.QueryContext(ctx, "SELECT id, name, task_prompt, mode FROM agent_schedules ORDER BY created_at, id")
	if err != nil {
		return err
	}
	type schedule struct {
		id, base string
		named    bool
	}
	var schedules []schedule
	for rows.Next() {
		var id, name, prompt, mode string
		if err := rows.Scan(&id, &name, &prompt, &mode); err != nil {
			rows.Close()
			return err
		}
		base := jobname.Normalize(name)
		named := base != ""
		if !named {
			base = jobname.FromPrompt(prompt, mode == "task")
		}
		schedules = append(schedules, schedule{id, base, named})
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}

	// Reserve existing explicit names before generating names for older rows.
	used := make(map[string]bool, len(schedules))
	for _, named := range []bool{true, false} {
		for _, job := range schedules {
			if job.named != named {
				continue
			}
			for number := 1; ; number++ {
				name := jobname.Candidate(job.base, number)
				if used[name] {
					continue
				}
				if _, err := tx.ExecContext(ctx, "UPDATE agent_schedules SET name = ? WHERE id = ?", name, job.id); err != nil {
					return err
				}
				used[name] = true
				break
			}
		}
	}
	if _, err := tx.ExecContext(ctx, "CREATE UNIQUE INDEX agent_schedules_name_unique ON agent_schedules(name)"); err != nil {
		return err
	}
	return tx.Commit()
}

func (*Migration009) Down(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	return migrateMessageMetadata(ctx, db, `
		DROP INDEX IF EXISTS agent_schedules_name_unique;
		ALTER TABLE agent_schedules DROP COLUMN name;`)
}
