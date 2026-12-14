package templates

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/a-h/templ"

	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/browser"
	"github.com/onionj/lili-agent/internal/locale"
	"github.com/stretchr/testify/require"
)

func TestBrowserInventoryCanClearInactiveProfileWithoutSiteDetails(t *testing.T) {
	inv := browser.Inventory{Storage: []browser.StoredSession{{Session: "chat-example", Bytes: 148 << 20}}}
	var html bytes.Buffer
	require.NoError(t, BrowserInventory(inv, nil, false, nil).Render(t.Context(), &html))
	require.Contains(t, html.String(), "148.0 MiB")
	require.Contains(t, html.String(), `value="clear_session"`)

	inv.Sessions = []browser.ActiveSession{{Session: "chat-example"}}
	html.Reset()
	require.NoError(t, BrowserInventory(inv, nil, false, nil).Render(t.Context(), &html))
	require.NotContains(t, html.String(), `value="clear_session"`)
}

func TestBrowserViewerHandoffAndMobileInput(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is needed to exercise the viewer event handlers")
	}
	output, err := exec.Command(node, "testdata/browser-viewer.cjs").CombinedOutput()
	require.NoError(t, err, "%s", output)
}

func TestBrowserHandoffOffersSameSessionViewerDuringLiveStep(t *testing.T) {
	step := agent.ToolExecutionRecord{Name: "browser", Arguments: `{"action":"handoff"}`}
	for _, tc := range []struct {
		session string
		done    bool
		link    bool
	}{
		{"tg:-5:topic:3", false, true},
		{"tg:-5:topic:3", true, false},
		{"", false, false},
	} {
		var buf bytes.Buffer
		require.NoError(t, LiveToolCall(step, tc.done, tc.session).Render(t.Context(), &buf))
		require.Equal(t, tc.link, strings.Contains(buf.String(), "/browser?session_id=tg%3A-5%3Atopic%3A3"))
		if tc.link {
			require.Contains(t, buf.String(), "Your input is needed")
			require.NotContains(t, buf.String(), `target="_blank"`)
			require.Contains(t, buf.String(), "data-open-chat-browser")
		}
	}
	step.Arguments = `{"action":"open","url":"https://demo.test/handoff"}`
	var buf bytes.Buffer
	require.NoError(t, LiveToolCall(step, false, "chat-test").Render(t.Context(), &buf))
	require.NotContains(t, buf.String(), "/browser?session_id=")
}

func TestBrowserViewerLocalizesManualAndStoredLoginControls(t *testing.T) {
	for _, lang := range []struct{ code, dir, take, save, forget string }{
		{"en", "ltr", "Take control", "Save browser session", "Forget saved session"},
		{"fa", "rtl", "کنترل را بگیر", "ذخیرهٔ نشست مرورگر", "پاک کردن نشست ذخیره‌شده"},
	} {
		var buf bytes.Buffer
		ctx := context.WithValue(t.Context(), LangKey, lang.code)
		require.NoError(t, BrowserViewer("chat-demo", false).Render(ctx, &buf))
		body := buf.String()
		require.Contains(t, body, `dir="`+lang.dir+`"`)
		require.Contains(t, body, T(ctx, locale.LayoutBackToChat))
		for _, label := range []string{lang.take, lang.save, lang.forget} {
			require.Contains(t, body, label)
		}
		require.NotContains(t, body, `type="password"`)
		require.Contains(t, body, `<textarea id="viewer-text"`)
	}
}

func TestBrowserPagesApplyThemeBeforeStylesheets(t *testing.T) {
	for _, page := range []templ.Component{
		PanelEntry("/chat", T(t.Context(), locale.LayoutBackToChat)),
		PanelEntry("/login?browser_session=chat-example", T(t.Context(), locale.ViewerTitle)),
		BrowserViewer("chat-example", true),
		BrowserViewer("chat-example", false),
	} {
		var rendered strings.Builder
		require.NoError(t, page.Render(t.Context(), &rendered))
		head, _, ok := strings.Cut(rendered.String(), `rel="stylesheet"`)
		require.True(t, ok)
		require.Contains(t, head, `<script src="/static/js/browser-theme.js"></script>`)
	}
}
