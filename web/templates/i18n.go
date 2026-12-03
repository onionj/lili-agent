package templates

import "github.com/onionj/lili-agent/internal/locale"

import (
	"context"
)

type ctxKey string

const LangKey ctxKey = "lang"

// GetLang extracts the language code from context, defaulting to "en"
func GetLang(ctx context.Context) string {
	if ctx == nil {
		return "en"
	}
	if v, ok := ctx.Value(LangKey).(string); ok && v != "" {
		return locale.Normalize(v)
	}
	if v, ok := ctx.Value("lang").(string); ok && v != "" {
		return locale.Normalize(v)
	}
	return "en"
}

// IsRTL returns true if the active language is Persian or Arabic
func IsRTL(ctx context.Context) bool {
	return locale.Direction(GetLang(ctx)) == "rtl"
}

func T(ctx context.Context, m *locale.Message) string { return locale.Text(GetLang(ctx), m) }

// Dir returns "rtl" or "ltr"
func Dir(ctx context.Context) string {
	if IsRTL(ctx) {
		return "rtl"
	}
	return "ltr"
}
