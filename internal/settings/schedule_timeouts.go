package settings

import (
	"fmt"
	"strconv"
	"time"

	"github.com/onionj/lili-agent/internal/scheduler"
)

type ScheduleTimeouts struct {
	ScheduleIdleSeconds   int `json:"schedule_idle_seconds"`
	ScheduleModelSeconds  int `json:"schedule_model_seconds"`
	ScheduleScriptSeconds int `json:"schedule_script_seconds"`
}

func DefaultScheduleTimeouts() ScheduleTimeouts {
	d := scheduler.DefaultTimeouts()
	return ScheduleTimeouts{int(d.Idle / time.Second), int(d.ModelRequest / time.Second), int(d.Script / time.Second)}
}

func (s ScheduleTimeouts) Durations() scheduler.Timeouts {
	return scheduler.Timeouts{
		Idle:         time.Duration(s.ScheduleIdleSeconds) * time.Second,
		ModelRequest: time.Duration(s.ScheduleModelSeconds) * time.Second,
		Script:       time.Duration(s.ScheduleScriptSeconds) * time.Second,
	}
}

func (s ScheduleTimeouts) Validate() error {
	const maxSeconds = (1<<63 - 1) / int64(time.Second)
	if s.ScheduleIdleSeconds < 0 || int64(s.ScheduleIdleSeconds) > maxSeconds ||
		s.ScheduleModelSeconds <= 0 || int64(s.ScheduleModelSeconds) > maxSeconds ||
		s.ScheduleScriptSeconds <= 0 || int64(s.ScheduleScriptSeconds) > maxSeconds {
		return fmt.Errorf("schedule timeouts must be valid durations in seconds; only inactivity can be zero")
	}
	return nil
}

// Set parses one of the persisted schedule timeout settings.
func (s *ScheduleTimeouts) Set(key, value string) error {
	n, err := strconv.Atoi(value)
	if err != nil {
		return err
	}
	next := *s
	switch key {
	case "schedule_idle_seconds":
		next.ScheduleIdleSeconds = n
	case "schedule_model_seconds":
		next.ScheduleModelSeconds = n
	case "schedule_script_seconds":
		next.ScheduleScriptSeconds = n
	default:
		return fmt.Errorf("unknown schedule timeout %q", key)
	}
	if err := next.Validate(); err != nil {
		return err
	}
	*s = next
	return nil
}
