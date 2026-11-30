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
	require.Contains(t, html, `aria-controls="main-sidebar-navigation" aria-expanded="true"`)
}

func TestPanelNavigationGroupsRelatedPagesInBothLanguages(t *testing.T) {
	for _, test := range []struct {
		lang   string
		labels []string
	}{
		{"en", []string{"Configuration", "Settings &amp; connections", "Workspace", "Agent tools", "Saved memory", "Scheduled tasks", "Monitoring &amp; maintenance", "Persona &amp; prompts", "Token usage", "Backup &amp; restore"}},
		{"fa", []string{"پیکربندی", "تنظیمات و اتصال‌ها", "فضای کار لیلی", "ابزارهای ایجنت", "حافظهٔ ذخیره‌شده", "کارهای زمان‌بندی‌شده", "پایش و نگهداری", "رفتار و پرامپت‌ها", "مصرف توکن", "پشتیبان‌گیری و بازگردانی"}},
	} {
		t.Run(test.lang, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), LangKey, test.lang)
			var page strings.Builder
			require.NoError(t, Layout("Settings", "settings").Render(ctx, &page))
			_, rest, found := strings.Cut(page.String(), `<nav class="nav-list"`)
			require.True(t, found)
			nav, _, found := strings.Cut(rest, "</nav>")
			require.True(t, found)
			require.Contains(t, nav, `aria-current="page"`)
			require.Equal(t, 1, strings.Count(nav, `aria-current="page"`))
			for _, label := range test.labels {
				_, rest, found := strings.Cut(nav, ">"+label+"<")
				require.True(t, found, "expected %q within the sidebar's section order", label)
				nav = rest
			}
		})
	}
}
