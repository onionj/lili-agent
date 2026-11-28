package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestRunCodeOperatorApproval(t *testing.T) {
	dir := t.TempDir()
	manager := safety.NewManager(true)
	tool := NewCodeRunnerTool(dir, time.Second, manager)
	ctx := scheduler.WithSession(context.Background(), "topic-a")
	// The trigger word is only printed as data. The marker records actual execution.
	payload := json.RawMessage(`{"language":"bash","code":"printf reboot >> marker"}`)
	run := func(turn context.Context, args json.RawMessage) any {
		t.Helper()
		result, err := tool.Execute(turn, args)
		require.NoError(t, err)
		return result
	}
	idOf := func(result any) string {
		t.Helper()
		status := result.(map[string]any)
		require.Equal(t, "requires_user_approval", status["status"])
		return status["approval_request_id"].(string)
	}

	normal := run(ctx, json.RawMessage(`{"language":"bash","code":"printf hello"}`)).(CodeExecutionResult)
	require.True(t, normal.Success)
	require.Equal(t, "hello", normal.Stdout)

	rejected := idOf(run(ctx, payload))
	_, err := manager.Decide(rejected, "topic-a", false)
	require.NoError(t, err)
	idOf(run(safety.WithApproval(ctx, rejected), payload))

	id := idOf(run(ctx, payload))
	_, err = manager.Decide(id, "topic-b", true)
	require.Error(t, err)
	_, err = manager.Decide(id, "topic-a", true)
	require.NoError(t, err)
	approved := safety.WithApproval(ctx, id)
	idOf(run(ctx, payload))
	idOf(run(scheduler.WithSession(approved, "topic-b"), payload))
	idOf(run(approved, json.RawMessage(`{"language":"sh","code":"printf reboot >> marker"}`)))
	idOf(run(approved, json.RawMessage(`{"language":"bash","code":"printf reboot >> marker","timeout_seconds":5}`)))
	idOf(run(approved, json.RawMessage(`{"language":"bash","code":"printf reboot >> other"}`)))
	require.NoFileExists(t, filepath.Join(dir, "marker"))
	require.NoFileExists(t, filepath.Join(dir, "other"))
	require.True(t, run(approved, payload).(CodeExecutionResult).Success)
	idOf(run(approved, payload))
	marker, err := os.ReadFile(filepath.Join(dir, "marker"))
	require.NoError(t, err)
	require.Equal(t, "reboot", string(marker))
}
