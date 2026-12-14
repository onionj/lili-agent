package browser

import (
	"strings"

	"github.com/google/uuid"
)

// JobPrefix separates private scheduled runs from user-visible chat browsers.
const JobPrefix = "_lili_job:"

func ValidChatSession(id string) bool {
	if len(id) == 0 || len(id) > 200 || strings.HasPrefix(id, JobPrefix) {
		return false
	}
	for _, ch := range id {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9', ch == ':', ch == '_', ch == '-':
		default:
			return false
		}
	}
	return true
}

// ValidViewerSession also accepts the isolated control handle of a running job.
func ValidViewerSession(id string) bool {
	if ValidChatSession(id) {
		return true
	}
	rest, ok := strings.CutPrefix(id, JobPrefix)
	job, run, found := strings.Cut(rest, ":")
	return ok && found && len(job) == 36 && len(run) == 36 && uuid.Validate(job) == nil && uuid.Validate(run) == nil
}
