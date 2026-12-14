package scheduler

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
)

// A nil selection inherits the normal tools. An empty selection explicitly disables tools.
type Toolsets []string

var groups = map[string][]string{
	"browser":    {"browser", "browser_sessions"},
	"web":        {"web_search", "fetch_web_page"},
	"files":      {"file_ops", "send_file"},
	"code":       {"run_code"},
	"memory":     {"manage_memory"},
	"history":    {"session_history"},
	"schedules":  {"schedule_task"},
	"settings":   {"manage_settings"},
	"whiteboard": {"whiteboard"},
}

func ToolsetNames() []string {
	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (sets Toolsets) Allows(tool string) bool {
	if sets == nil {
		return true
	}
	for _, set := range sets {
		if slices.Contains(groups[set], tool) {
			return true
		}
	}
	return false
}

func (sets Toolsets) databaseValue() (any, error) {
	if sets == nil {
		return nil, nil
	}
	for _, set := range sets {
		if _, ok := groups[set]; !ok {
			return nil, fmt.Errorf("unknown toolset %q", set)
		}
	}
	value, err := json.Marshal(sets)
	return string(value), err
}

func (m *Manager) UpdateToolsets(ctx context.Context, id, session string, sets Toolsets) error {
	value, err := sets.databaseValue()
	if err != nil {
		return err
	}
	result, err := m.db.ExecContext(ctx, "UPDATE agent_schedules SET enabled_toolsets=?, updated_at=CURRENT_TIMESTAMP WHERE id=? AND (?='' OR session_id=?) AND mode='task'", value, id, session, session)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return err
}
