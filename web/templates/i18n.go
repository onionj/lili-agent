package templates

import (
	"context"
	"strings"
)

type ctxKey string

const LangKey ctxKey = "lang"

// GetLang extracts the language code from context, defaulting to "en"
func GetLang(ctx context.Context) string {
	if ctx == nil {
		return "en"
	}
	if v, ok := ctx.Value(LangKey).(string); ok && v != "" {
		return strings.ToLower(v)
	}
	if v, ok := ctx.Value("lang").(string); ok && v != "" {
		return strings.ToLower(v)
	}
	return "en"
}

// IsRTL returns true if the active language is Persian or Arabic
func IsRTL(ctx context.Context) bool {
	l := GetLang(ctx)
	return l == "fa" || l == "ar"
}

// T returns English or Persian text based on the active language
func T(ctx context.Context, en, fa string) string {
	if IsRTL(ctx) {
		return fa
	}
	return en
}

// Dir returns "rtl" or "ltr"
func Dir(ctx context.Context) string {
	if IsRTL(ctx) {
		return "rtl"
	}
	return "ltr"
}
