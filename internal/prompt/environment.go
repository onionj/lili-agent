package prompt

import (
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/onionj/lili-agent/pkg/jalali"
)

// Environment holds date formatting inputs fixed at conversation creation.
type Environment struct {
	CreatedAt time.Time
	Language  string
	Origin    string
}

func (e Environment) persian() bool {
	language, _, _ := strings.Cut(strings.ReplaceAll(e.Language, "_", "-"), "-")
	return strings.EqualFold(language, "fa")
}

func (e Environment) description() string {
	date := e.CreatedAt.UTC().Format("2006-01-02")
	zone := "UTC"
	if e.persian() {
		date = jalali.FormatDateOnly(e.CreatedAt, true)
		zone = "Tehran, Jalali"
	}
	description := fmt.Sprintf("Session start date (%s): %s | System: %s/%s", zone, date, runtime.GOOS, runtime.GOARCH)
	if e.Origin != "" {
		description += " | Session origin: " + e.Origin
	}
	return description
}

func (e Environment) MessageTimePrefix(at time.Time) string {
	stamp := at.UTC().Format("2006-01-02 15:04 UTC")
	if e.persian() {
		stamp = jalali.Format(at, true) + " Asia/Tehran (UTC+03:30)"
	}
	return "[" + stamp + "] "
}
