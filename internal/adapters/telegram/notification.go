package telegram

import (
	"context"
	"strconv"
	"strings"

	"github.com/onionj/lili-agent/internal/attachments"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/onionj/lili-agent/internal/transport"

	"github.com/onionj/lili-agent/internal/channel"
)

var _ transport.Adapter = (*Bot)(nil)

const NotificationChannel = "telegram"

func (*Bot) ChannelID() string { return NotificationChannel }

func notificationDestination(chat int64, topic int) channel.Destination {
	d := channel.Destination{Channel: NotificationChannel, Chat: strconv.FormatInt(chat, 10)}
	if topic != 0 {
		d.Topic = strconv.Itoa(topic)
	}
	return d
}
func (b *Bot) SendNotification(ctx context.Context, d channel.Destination, message string) error {
	chat, err := strconv.ParseInt(d.Chat, 10, 64)
	if err != nil {
		return err
	}
	var topic int
	if d.Topic != "" {
		topic, err = strconv.Atoi(d.Topic)
		if err != nil {
			return err
		}
	}
	return b.SendMessageContext(ctx, chat, topic, message)
}

// Open configures a Telegram adapter for this installation.
func Open(rt transport.Runtime) (transport.Adapter, error) {
	if rt.Env.TelegramBotToken == "" {
		return nil, nil
	}
	b, err := NewBot(rt.Env.TelegramBotToken, rt.Env.TelegramProxyURL, rt.Agent, rt.Logger)
	if err != nil {
		rt.Logger.Warn("telegram bot could not be initialized (check token or network)", map[string]any{"error": err.Error()})
		return nil, nil
	}
	b.SetSafetyManager(rt.Safety)
	b.SetWorkspaceDir(rt.Env.WorkspaceDir)
	b.SetTranscriber(func() attachments.Transcriber { return rt.Settings.Get().Transcriber() })
	update := func(s settings.Settings) { b.SetAllowedUsers(strings.Split(s.TelegramAllowedUsers, ",")) }
	update(rt.Settings.Get())
	rt.Settings.OnChange(update)
	return b, nil
}
