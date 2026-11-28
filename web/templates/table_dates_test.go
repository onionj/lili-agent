package templates

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTableDatesAtTehranNewYear(t *testing.T) {
	instant := time.Date(2026, 3, 20, 20, 30, 42, 0, time.UTC)
	fa := context.WithValue(context.Background(), LangKey, "fa")
	en := context.WithValue(context.Background(), LangKey, "en")
	require.Equal(t, "۱۴۰۵/۰۱/۰۱ ۰۰:۰۰", formatTime(fa, &instant))
	require.Equal(t, "۱۴۰۵/۰۱/۰۱ ۰۰:۰۰", formatMemoryTime(fa, instant))
	require.Equal(t, "۱۴۰۵/۰۱/۰۱ ۰۰:۰۰:۴۲", formatLogTime(fa, instant))
	require.Equal(t, instant.Local().Format("2006-01-02 15:04"), formatTime(en, &instant))
	require.Equal(t, instant.Local().Format("15:04:05 - 2006/01/02"), formatLogTime(en, instant))
	require.Equal(t, "—", formatTime(fa, nil))
}
