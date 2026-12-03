package locale

import (
	"strings"
)

type Message struct{ english string }
type translations map[*Message]string

var messages []*Message

func defineMessage(english string) *Message {
	m := &Message{english: english}
	messages = append(messages, m)
	return m
}

// English is the built-in fallback. Register each additional language here.
type Language struct{ Code, Name, Direction string }
type catalog struct {
	Language
	messages translations
}

var languages = []catalog{
	{Language{"en", "English", "ltr"}, nil},
	{Language{"fa", "فارسی", "rtl"}, persianMessages},
}

func Languages() []Language {
	list := make([]Language, 0, len(languages))
	for _, c := range languages {
		list = append(list, c.Language)
	}
	return list
}
func Codes() []string {
	codes := make([]string, 0, len(languages))
	for _, c := range languages {
		codes = append(codes, c.Code)
	}
	return codes
}
func Supported(code string) bool {
	for _, c := range languages {
		if strings.EqualFold(c.Code, code) {
			return true
		}
	}
	return false
}

func resolve(lang string) catalog {
	code := strings.TrimSpace(lang)
	for code != "" {
		for _, c := range languages {
			if strings.EqualFold(c.Code, code) {
				return c
			}
		}
		i := strings.LastIndexByte(code, '-')
		if i < 0 {
			break
		}
		code = code[:i]
	}
	return languages[0]
}
func Normalize(lang string) string { return resolve(lang).Code }
func Direction(lang string) string { return resolve(lang).Direction }

func Text(lang string, m *Message) string {
	if value := resolve(lang).messages[m]; value != "" {
		return value
	}
	return m.english
}
