package telegram

import (
	"context"
	"github.com/onionj/lili-agent/internal/scheduler"
	"strconv"
)

const NotificationChannel = "telegram"

func notificationDestination(chat int64, topic int) scheduler.Destination {
	d := scheduler.Destination{Channel: NotificationChannel, Chat: strconv.FormatInt(chat, 10)}
	if topic != 0 {
		d.Topic = strconv.Itoa(topic)
	}
	return d
}
func (b *Bot) SendNotification(ctx context.Context, d scheduler.Destination, message string) error {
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
