package agent

import (
	"strings"
	"unicode"

	"github.com/onionj/lili-agent/internal/tools"
)

const historySnippetChars = 280

func historySnippet(marked string) string {
	chars := []rune(marked)
	const matchContext = historySnippetChars / 3
	for i, r := range chars {
		if r == 1 {
			if len(chars) > historySnippetChars && i > matchContext {
				chars = append([]rune("… "), chars[i-matchContext:]...)
			}
			break
		}
	}
	text := strings.NewReplacer("\x01", "", "\x02", "", "\x03", " … ").Replace(string(chars))
	clean := []rune(text)
	return string(clean[:min(len(clean), historySnippetChars)])
}

type historyPassage struct {
	offset int
	text   string
}

// Group neighboring short sentences to retain context and bound the embedding batch.
func historyPassages(chunk string, offset int) []historyPassage {
	chars := []rune(chunk)
	var passages []historyPassage
	start := 0
	for start < len(chars) {
		for start < len(chars) && unicode.IsSpace(chars[start]) {
			start++
		}
		if start == len(chars) {
			break
		}
		end := min(start+historySnippetChars, len(chars))
		const minPassage = 120
		for i := start; i < end; i++ {
			paragraphEnd := i-start >= 48 && chars[i] == '\n' && i+1 < len(chars) && chars[i+1] == '\n'
			sentenceEnd := end < len(chars) && i-start+1 >= minPassage && strings.ContainsRune(".!?؟。！\n", chars[i])
			if paragraphEnd || sentenceEnd {
				end = i + 1
				break
			}
		}
		if end < len(chars) && !unicode.IsSpace(chars[end]) && !unicode.IsSpace(chars[end-1]) &&
			!strings.ContainsRune(".!?؟。！", chars[end-1]) {
			// A paragraph without punctuation can fill the window. Keep its words intact where possible.
			for i := end - 1; i >= start+minPassage; i-- {
				if unicode.IsSpace(chars[i]) {
					end = i
					break
				}
			}
		}
		passages = append(passages, historyPassage{offset + start, strings.TrimRightFunc(string(chars[start:end]), unicode.IsSpace)})
		start = end
	}
	return passages
}

func lexicalMatch(matches []tools.SessionHistoryMatch, id string) bool {
	for _, match := range matches {
		if match.MessageID == id {
			return true
		}
	}
	return false
}
