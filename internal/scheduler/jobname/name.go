package jobname

import (
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

const MaxLength = 80

// Normalize keeps words in their original language and joins them with hyphens.
func Normalize(value string) string {
	var name strings.Builder
	separator := false
	for _, r := range strings.ToLower(norm.NFC.String(value)) {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			if separator && name.Len() > 0 {
				name.WriteByte('-')
			}
			name.WriteRune(r)
			separator = false
		case unicode.IsMark(r) && !separator && name.Len() > 0:
			name.WriteRune(r)
		default:
			separator = true
		}
	}
	return name.String()
}

func FromPrompt(prompt string, task bool) string {
	prompt = strings.TrimSpace(prompt)
	if prefix, _, ok := strings.Cut(prompt, ":"); task && ok {
		switch prefix {
		case "code", "python", "bash", "sh":
			return "schedule"
		}
	}
	line, _, _ := strings.Cut(prompt, "\n")
	if name := Normalize(line); name != "" {
		return candidate(name, "")
	}
	return "schedule"
}

func Candidate(base string, number int) string {
	if number == 1 {
		return candidate(base, "")
	}
	return candidate(base, "-"+strconv.Itoa(number))
}

func candidate(base, suffix string) string {
	runes := []rune(base)
	if limit := MaxLength - len(suffix); len(runes) > limit {
		base = strings.TrimRight(string(runes[:limit]), "-")
	}
	return base + suffix
}
