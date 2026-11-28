package scheduler

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestIdleTimeoutFollowsProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := watchActivity(context.Background(), time.Second)
		defer stop()
		for range 5 {
			time.Sleep(750 * time.Millisecond)
			require.NoError(t, ctx.Err())
			ReportProgress(ctx)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		require.ErrorIs(t, context.Cause(ctx), ErrTaskIdle)
	})
}

func TestScheduledScriptHasIndependentDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &Runner{timeouts: func() Timeouts {
			return Timeouts{Idle: time.Second, ModelRequest: time.Minute, Script: 3 * time.Second}
		}}
		r.SetCodeRunner(func(ctx context.Context, _, _ string) (string, error) {
			time.Sleep(2 * time.Second)
			require.NoError(t, ctx.Err())
			<-ctx.Done()
			return "", ctx.Err()
		})
		start := time.Now()
		_, err := r.executeTask(context.Background(), Job{TaskPrompt: "python: print(42)"})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, 3*time.Second, time.Since(start))
	})
}
