package agent

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHistoryPassagesKeepWordBoundariesAndUnicodeOffsets(t *testing.T) {
	for _, word := range []string{"یادداشت‌های", "workshop"} {
		t.Run(word, func(t *testing.T) {
			first := strings.Repeat(word+" ", 40)
			const tail = "کلید پشت ساعت است. The clock marks the location."
			original := []rune(first + "\n\n" + tail)
			passages := historyPassages(string(original), 768)
			var words []string
			for _, passage := range passages {
				start := passage.offset - 768
				text := []rune(passage.text)
				require.LessOrEqual(t, len(text), historySnippetChars)
				require.Equal(t, passage.text, string(original[start:start+len(text)]))
				words = append(words, strings.Fields(passage.text)...)
			}
			require.Equal(t, strings.Fields(string(original)), words)
		})
	}
}
