package settings

import (
	"errors"
	"strconv"
	"strings"
)

// TelegramSenderIDs validates the complete allowlist before authorizing any sender.
func TelegramSenderIDs(entries []string) (map[int64]bool, error) {
	ids := make(map[int64]bool, len(entries))
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if strings.HasPrefix(entry, "@") {
			return nil, errors.New("the Telegram allowlist contains a username; replace it in Settings with the account's positive numeric user ID")
		}
		id, err := strconv.ParseUint(entry, 10, 63)
		if err != nil || id == 0 {
			return nil, errors.New("the Telegram allowlist requires comma-separated positive numeric user IDs")
		}
		ids[int64(id)] = true
	}
	return ids, nil
}

func (s Settings) TelegramAllowlistStatus() string {
	if strings.TrimSpace(s.TelegramAllowedUsers) == "" {
		return "No senders authorized: the Telegram allowlist is empty."
	}
	if _, err := TelegramSenderIDs(strings.Split(s.TelegramAllowedUsers, ",")); err != nil {
		return "All senders are blocked: " + err.Error() + "."
	}
	return "Numeric sender IDs configured."
}
