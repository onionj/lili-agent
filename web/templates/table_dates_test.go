package templates

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTableDateCarriesAnUnambiguousInstant(t *testing.T) {
	instant := time.Date(2026, 3, 21, 0, 0, 42, 0, time.FixedZone("fixture", 12600))
	var markup strings.Builder
	require.NoError(t, LocalTime(instant, "schedule-time", true).Render(t.Context(), &markup))
	require.Contains(t, markup.String(), `datetime="2026-03-20T20:30:42Z"`)
	require.Contains(t, markup.String(), "data-local-time")
	require.Contains(t, markup.String(), "data-seconds")
	markup.Reset()
	require.NoError(t, LocalTime(time.Time{}, "", false).Render(t.Context(), &markup))
	require.Contains(t, markup.String(), "—")
	require.NotContains(t, markup.String(), "datetime")
}

func TestTableDatesUseBrowserTimeZoneOnNavigationAndPartialUpdates(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is needed to exercise browser time formatting")
	}
	const check = `
const assert = require('node:assert/strict');
const callbacks = {};
const time = (dateTime, seconds = false) => ({
  dateTime,
  hasAttribute: () => seconds,
  matches: () => true,
  querySelectorAll: () => [],
});
const initial = time('2026-03-20T20:30:42Z', true);
global.document = {
  documentElement: {lang: 'fa-IR'},
  addEventListener: (name, callback) => callbacks[name] = callback,
  querySelectorAll: () => [initial],
};
require('../static/js/local-time.js');
callbacks.DOMContentLoaded();
assert.equal(initial.textContent, process.argv[1]);
assert.equal(initial.title, process.env.TZ);
const fragment = time('2026-03-20T20:30:42Z');
document.documentElement.lang = 'en';
callbacks['htmx:load']({detail: {elt: fragment}});
assert.equal(fragment.textContent, process.argv[2]);
const arabic = time(fragment.dateTime);
document.documentElement.lang = 'ar';
callbacks['htmx:load']({detail: {elt: {querySelectorAll: () => [arabic]}}});
assert.equal(arabic.textContent, process.argv[2]);
`
	for _, test := range []struct{ zone, persian, english string }{
		{"Asia/Tehran", "۱۴۰۵/۰۱/۰۱ ۰۰:۰۰:۴۲", "2026-03-21 00:00"},
		{"America/Los_Angeles", "۱۴۰۴/۱۲/۲۹ ۱۳:۳۰:۴۲", "2026-03-20 13:30"},
		{"Asia/Tokyo", "۱۴۰۵/۰۱/۰۱ ۰۵:۳۰:۴۲", "2026-03-21 05:30"},
	} {
		t.Run(test.zone, func(t *testing.T) {
			cmd := exec.Command(node, "-e", check, test.persian, test.english)
			cmd.Env = append(cmd.Environ(), "TZ="+test.zone)
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", output)
		})
	}
}
