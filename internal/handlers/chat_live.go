package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"github.com/gin-gonic/gin"
)

// Each web turn owns its journal. Readers replay from the beginning, then
// follow notifications without holding a lock while writing to the browser.
type chatLiveTurn struct {
	mu      sync.Mutex
	events  []string
	changed chan struct{}
	closed  bool
}

func (t *chatLiveTurn) publish(event string, data any) string {
	b, _ := json.Marshal(data)
	t.mu.Lock()
	defer t.mu.Unlock()
	frame := fmt.Sprintf("event: %s\ndata: %s\n\n", event, b)
	t.events = append(t.events, frame)
	close(t.changed)
	t.changed = make(chan struct{})
	return frame
}

func (t *chatLiveTurn) finish() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	close(t.changed)
}

func (h *WebHandler) chatLive(c *gin.Context) {
	value, ok := h.liveTurns.Load(c.DefaultQuery("session_id", "web-default"))
	if !ok {
		c.Status(http.StatusNoContent)
		return
	}
	turn := value.(*chatLiveTurn)
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-store")
	c.Header("X-Accel-Buffering", "no")
	cursor := 0
	for {
		turn.mu.Lock()
		events := turn.events[cursor:]
		cursor = len(turn.events)
		changed, closed := turn.changed, turn.closed
		turn.mu.Unlock()
		for _, event := range events {
			if _, err := c.Writer.WriteString(event); err != nil {
				return
			}
		}
		c.Writer.Flush()
		if closed {
			return
		}
		select {
		case <-changed:
		case <-c.Request.Context().Done():
			return
		}
	}
}
