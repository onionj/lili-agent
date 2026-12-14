package templates

import (
	"context"
	"html"
	"os/exec"
	"strings"
	"testing"

	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/stretchr/testify/require"
)

func TestScheduleFormSubmitsReminderInBrowserTimeZone(t *testing.T) {
	var page strings.Builder
	require.NoError(t, SchedulesPage(nil, PanelPage{Number: 1}).Render(context.Background(), &page))
	_, tail, found := strings.Cut(page.String(), `hx-on::config-request="`)
	require.True(t, found, "the schedule form must prepare the outgoing request")
	hook, _, found := strings.Cut(tail, `"`)
	require.True(t, found)

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is needed to execute the form's JavaScript")
	}
	const check = `
const assert = require('node:assert/strict');
const configure = new Function('event', process.argv[1]);
const parameters = {type: 'reminder', run_at: '2035-05-11T10:15'};
configure({detail: {parameters}});
assert.equal(parameters.run_at, '2035-05-11T06:45:00.000Z');
const daily = {type:'daily',daily_time:'09:15'};
configure({detail:{parameters:daily}});
assert.equal(daily.timezone,'Asia/Tehran');
`
	cmd := exec.Command(node, "-e", check, html.UnescapeString(hook))
	cmd.Env = append(cmd.Environ(), "TZ=Asia/Tehran")
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
}

func TestDailyScheduleShowsReadableLocalTime(t *testing.T) {
	var row strings.Builder
	job := scheduler.Job{SessionID: "chat-example", IsRecurring: true, Mode: scheduler.ModeTask, CronExpr: "CRON_TZ=Asia/Tehran 5 9 * * *"}
	require.NoError(t, ScheduleRow(job).Render(context.Background(), &row))
	require.Contains(t, row.String(), "09:05")
	require.Contains(t, row.String(), "Asia/Tehran")
	require.NotContains(t, row.String(), "CRON_TZ=")
	require.Contains(t, row.String(), "/chat?session_id=chat-example")
	require.NotContains(t, row.String(), ">chat-example<")
}
