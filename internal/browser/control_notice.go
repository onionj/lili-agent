package browser

import (
	"context"
	"time"
)

const HumanControlNotice = "The user controls the browser. Do not retry or wait. Continue independent work or explain what is blocked."
const ReturnedControlNotice = "The user returned control. Read the current page and verify the account before continuing. This does not confirm payment or authorize a new action."

type controlChange struct {
	id    string
	owner string
}

// Only the most recent transition matters. No page content or user input is
// copied into the conversation, and a scheduled run cannot steer its parent.
func (c *Client) noteControl(session string, state State) {
	if !ValidChatSession(session) || state.BrowserID == "" {
		return
	}
	change := &controlChange{state.BrowserID, state.State}
	c.controlChanges.Store(session, change)
	time.AfterFunc(15*time.Minute, func() { c.controlChanges.CompareAndDelete(session, change) })
}

func (c *Client) AcknowledgeReturn(session, id string) {
	if v, ok := c.controlChanges.Load(session); ok {
		change := v.(*controlChange)
		if change.id == id && change.owner == "agent" {
			c.controlChanges.CompareAndDelete(session, change)
		}
	}
}

func (c *Client) ControlNotice(ctx context.Context, session string) string {
	v, ok := c.controlChanges.Load(session)
	if !ok {
		return ""
	}
	change := v.(*controlChange)
	check, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	state, err := c.State(check, session)
	if err != nil || !c.controlChanges.CompareAndDelete(session, change) || state.BrowserID != change.id || state.State != change.owner {
		return ""
	}
	if change.owner == "human" {
		return HumanControlNotice
	}
	return ReturnedControlNotice
}
