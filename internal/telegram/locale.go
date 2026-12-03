package telegram

import "github.com/onionj/lili-agent/internal/locale"

func (b *Bot) text(m *locale.Message) string {
	lang := "en"
	if b.agent != nil {
		lang = b.agent.GetConfig().DefaultLanguage
	}
	return locale.Text(lang, m)
}
