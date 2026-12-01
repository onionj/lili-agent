package safety_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/onionj/lili-agent/internal/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApprovalRequestsExpireAfterTwoMinutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mgr := safety.NewManager(true)
		execution := safety.Execution{Session: "fixture", Language: "bash", TimeoutSeconds: 10}
		const command = "printf 'example'"
		pending := mgr.CreatePending("run_code", command, "fixture", execution)
		approved := mgr.CreatePending("run_code", command, "fixture", execution)
		_, err := mgr.Decide(approved.ID, execution.Session, true)
		require.NoError(t, err)

		time.Sleep(2*time.Minute - time.Nanosecond)
		require.Len(t, mgr.ListPending(), 1)
		_, ok := mgr.Get(pending.ID)
		require.True(t, ok)

		time.Sleep(time.Nanosecond)
		require.Empty(t, mgr.ListPending())
		_, ok = mgr.Get(pending.ID)
		require.False(t, ok)
		_, err = mgr.Decide(pending.ID, execution.Session, true)
		require.Error(t, err)
		require.False(t, mgr.ConsumeApproval(safety.WithApproval(context.Background(), approved.ID), "run_code", command, execution))
	})
}

func TestSafetyManager(t *testing.T) {
	mgr := safety.NewManager(true)

	// Dangerous commands
	isDangerous, _ := mgr.CheckSafety("rm -rf /")
	assert.True(t, isDangerous)

	isDangerous, _ = mgr.CheckSafety("sudo apt-get install something")
	assert.True(t, isDangerous)

	isDangerous, _ = mgr.CheckSafety("DROP TABLE users;")
	assert.True(t, isDangerous)

	// Safe commands
	isDangerous, _ = mgr.CheckSafety("echo 'hello world'")
	assert.False(t, isDangerous)

	isDangerous, _ = mgr.CheckSafety("python3 script.py")
	assert.False(t, isDangerous)

	// Pending request & decision
	req := mgr.CreatePending("run_code", "rm -rf /tmp/data", "deleting data", safety.Execution{})
	assert.Equal(t, safety.StatusPending, req.Status)

	decided, err := mgr.Decide(req.ID, "", true)
	require.NoError(t, err)
	assert.Equal(t, safety.StatusApproved, decided.Status)

	// Disable safety
	mgr.SetEnabled(false)
	isDangerous, _ = mgr.CheckSafety("rm -rf /")
	assert.False(t, isDangerous)
}

func TestDecisionsAreFinalAndSnapshotsIndependent(t *testing.T) {
	for _, approve := range []bool{true, false} {
		mgr := safety.NewManager(true)
		req := mgr.CreatePending("run_code", "printf 'reboot'", "fixture", safety.Execution{})
		mgr.ListPending()[0].Command = "changed"
		got, ok := mgr.Get(req.ID)
		require.True(t, ok)
		require.Equal(t, "printf 'reboot'", got.Command)
		decided, err := mgr.Decide(req.ID, "", approve)
		require.NoError(t, err)
		require.Equal(t, safety.StatusPending, req.Status)
		require.Equal(t, safety.StatusPending, got.Status)
		_, err = mgr.Decide(req.ID, "", !approve)
		require.Error(t, err)
		current, _ := mgr.Get(req.ID)
		require.Equal(t, decided.Status, current.Status)
	}
}

func TestOneConcurrentDecisionSucceeds(t *testing.T) {
	mgr := safety.NewManager(true)
	req := mgr.CreatePending("run_code", "printf 'reboot'", "fixture", safety.Execution{})
	results := make(chan error, 16)
	for i := 0; i < cap(results); i++ {
		go func(approve bool) {
			_, err := mgr.Decide(req.ID, "", approve)
			results <- err
		}(i%2 == 0)
	}
	winners := 0
	for i := 0; i < cap(results); i++ {
		if <-results == nil {
			winners++
		}
	}
	require.Equal(t, 1, winners)
}

func TestWebApprovalCancellationInvalidatesButtons(t *testing.T) {
	mgr := safety.NewManager(true)
	ctx, cancel := context.WithCancel(t.Context())
	req := mgr.CreatePending("run_code", "fixture", "fixture", safety.Execution{Session: "chat", Web: true})
	cancel()
	require.ErrorIs(t, mgr.WaitWeb(ctx, req), context.Canceled)
	require.Empty(t, mgr.ListPending())
	_, err := mgr.DecideWeb(req.ID, "chat", true)
	require.Error(t, err)
}
