package attachments

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSaveTextPreviewEndsAtUnicodeBoundary(t *testing.T) {
	prefix := strings.Repeat("a", 8191)
	text := prefix + "سلام"

	received, err := Save(t.TempDir(), Input{Name: "notes.txt", Body: strings.NewReader(text)}, 16<<10)

	require.NoError(t, err)
	require.NotEmpty(t, received.Excerpt)
	require.Equal(t, prefix+"\n[Preview truncated. Read the saved file for the rest.]", received.Excerpt)
}
