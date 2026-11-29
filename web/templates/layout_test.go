package templates

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLayoutPreparesThemeBeforeLoadingPanelAssets(t *testing.T) {
	var page strings.Builder
	require.NoError(t, Layout("Settings", "settings").Render(context.Background(), &page))

	html := page.String()
	stylesheet := strings.Index(html, `href="/static/css/app.css"`)
	require.Greater(t, stylesheet, 0)
	earlyHead := html[:stylesheet]
	require.Contains(t, earlyHead, `name="color-scheme"`)
	require.Contains(t, earlyHead, `background-color: #101c20`)
	require.Contains(t, earlyHead, `background-color: #eef5f7`)
	require.Contains(t, earlyHead, `localStorage.getItem('lili_theme')`)
	require.Contains(t, html, `<script defer src="/static/js/htmx.min.js"`)
}

func TestLayoutMarksPanelNavigationSeparatelyFromLogout(t *testing.T) {
	var page strings.Builder
	require.NoError(t, Layout("Settings", "settings").Render(context.Background(), &page))
	html := page.String()
	require.Contains(t, html, `data-lili-panel`)
	require.Contains(t, html, `<script defer src="/static/js/panel-navigation.js"`)
	require.Contains(t, html, `<a data-panel-link href="/memories"`)
	require.Contains(t, html, `<a href="/logout"`)
}
