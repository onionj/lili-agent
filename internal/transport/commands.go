package transport

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/locale"
	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
)

type Command struct {
	Name          string
	Aliases       []string
	Description   *locale.Message
	Immediate     bool
	ShowsProgress bool
	AcceptsText   bool
	run           func(Commands, context.Context, CommandRequest) CommandReply
}

type CommandRequest struct {
	SessionID       string
	Args            string
	Language        string
	Topic           string
	Help            *locale.Message
	AskExample      string
	Stop            func() bool
	Busy            func() bool
	CanManageSafety bool
	WaitForApproval bool
}

type CommandReply struct {
	Role     string
	Text     string
	Decision *safety.ApprovalRequest
}

type Commands struct {
	Agent  *agent.Agent
	Safety *safety.Manager
	Logger *logger.Logger
}

var commandList = []Command{
	{Name: "start", Description: locale.MenuStart, run: Commands.help},
	{Name: "ask", AcceptsText: true, Description: locale.MenuAsk, run: Commands.ask},
	{Name: "read", Description: locale.MenuRead, Immediate: true, run: Commands.read},
	{Name: "stop", Aliases: []string{"cancel"}, Description: locale.MenuStop, Immediate: true, run: Commands.stop},
	{Name: "clear", Aliases: []string{"reset"}, Description: locale.MenuClear, run: Commands.clear},
	{Name: "compact", Aliases: []string{"compress"}, Description: locale.MenuCompact, ShowsProgress: true, run: Commands.compact},
	{Name: "learn", AcceptsText: true, Description: locale.MenuLearn, ShowsProgress: true, run: Commands.learn},
	{Name: "safety", Description: locale.MenuSafety, Immediate: true, run: Commands.safety},
	{Name: "prompt", Description: locale.MenuPrompt, run: Commands.prompt},
	{Name: "memory", Aliases: []string{"facts"}, Description: locale.MenuMemory, run: Commands.memory},
	{Name: "refresh_memory", Description: locale.MenuRefreshMemory, run: Commands.refreshMemory},
	{Name: "remember", AcceptsText: true, Description: locale.MenuRemember, run: Commands.remember},
	{Name: "status", Description: locale.MenuStatus, run: Commands.status},
	{Name: "approve", Immediate: true, run: Commands.approve},
	{Name: "reject", Immediate: true, run: Commands.reject},
	{Name: "title", Aliases: []string{"rename"}, Description: locale.ChatNameCurrentSessionWithAi, run: Commands.title},
	{Name: "help", Description: locale.MenuHelp, run: Commands.help},
}

func CommandMenu() []Command {
	var menu []Command
	for _, cmd := range commandList {
		if cmd.Description != nil {
			menu = append(menu, cmd)
		}
	}
	return menu
}

// ParseCommand accepts slash text or a native command name prefixed with a slash.
func ParseCommand(text string) (cmd Command, args, target string) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "/") {
		return
	}
	head := strings.Fields(text)[0]
	name, target, _ := strings.Cut(strings.ToLower(head[1:]), "@")
	args = strings.TrimSpace(strings.TrimPrefix(text, head))
	for _, command := range commandList {
		if command.Name == name {
			return command, args, target
		}
		for _, alias := range command.Aliases {
			if alias == name {
				return command, args, target
			}
		}
	}
	return
}

// Input is a message normalized from either slash text or a native command.
type Input struct {
	Text    string
	Command Command
	Args    string
	Target  string
	Hint    bool
}

func ParseInput(text string, hasAttachments bool) Input {
	in := Input{Text: strings.TrimSpace(text)}
	if hasAttachments {
		return in
	}
	in.Hint = in.Text == "?" || in.Text == "؟"
	in.Command, in.Args, in.Target = ParseCommand(in.Text)
	if in.Command.Name == "ask" && agent.HasMessageText(in.Args) {
		in.Text, in.Command = in.Args, Command{}
	}
	return in
}

func (c Commands) Execute(ctx context.Context, cmd Command, req CommandRequest) CommandReply {
	if cmd.run == nil {
		return CommandReply{}
	}
	reply := cmd.run(c, ctx, req)
	if reply.Role == "" {
		reply.Role = llm.RoleAssistant
	}
	return reply
}

func (r CommandRequest) text(m *locale.Message) string { return locale.Text(r.Language, m) }

func (r CommandRequest) reply(m *locale.Message) CommandReply { return CommandReply{Text: r.text(m)} }

func (c Commands) Hint(r CommandRequest) CommandReply {
	if (r.Busy != nil && r.Busy()) || c.Agent.IsSessionRunning(r.SessionID) {
		return r.reply(locale.ChatBusy)
	}
	return r.reply(locale.ChatHint)
}

func (Commands) help(_ context.Context, r CommandRequest) CommandReply {
	if r.Help != nil {
		return r.reply(r.Help)
	}
	example := r.AskExample
	if example == "" {
		example = "/ask"
	}
	return CommandReply{Text: fmt.Sprintf(r.text(locale.HelpText), example)}
}

func (Commands) ask(_ context.Context, r CommandRequest) CommandReply {
	return r.reply(locale.AskUsage)
}

func (c Commands) read(ctx context.Context, r CommandRequest) CommandReply {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := c.Agent.GetSessionStore().MarkSessionRead(ctx, r.SessionID); err != nil {
		return r.reply(locale.ReadFailed)
	}
	return r.reply(locale.ReadDone)
}

func (c Commands) stop(_ context.Context, r CommandRequest) CommandReply {
	if r.Stop != nil {
		if r.Stop() {
			return r.reply(locale.StopDone)
		}
	} else if c.Agent.CancelSession(r.SessionID) {
		return r.reply(locale.StopDone)
	}
	return r.reply(locale.StopIdle)
}

func (c Commands) clear(ctx context.Context, r CommandRequest) CommandReply {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := c.Agent.ClearSession(ctx, r.SessionID); err != nil {
		c.Logger.Warn("could not clear conversation", map[string]any{"error": err.Error()})
		return r.reply(locale.ClearFailed)
	}
	return r.reply(locale.ClearDone)
}

func (c Commands) compact(ctx context.Context, r CommandRequest) CommandReply {
	heading := "**" + r.text(locale.WebContextCompacted) + "**"
	summary, err := c.Agent.CompressSessionWithNotice(ctx, r.SessionID, heading)
	reply := CommandReply{Role: agent.RoleCompactionNotice}
	switch {
	case err != nil:
		reply.Text = r.text(locale.CompactFailed) + err.Error()
	case summary == "":
		reply.Text = r.text(locale.CompactEmpty)
	default:
		reply.Text = heading + "\n\n" + summary
	}
	return reply
}

func (c Commands) memory(ctx context.Context, r CommandRequest) CommandReply {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	memories, err := c.Agent.GetMemoryManager().List(ctx, 20)
	if err != nil || len(memories) == 0 {
		return r.reply(locale.MemoryEmpty)
	}
	var text strings.Builder
	text.WriteString(r.text(locale.MemoryList))
	for i, mem := range memories {
		fmt.Fprintf(&text, "%d. %s\n", i+1, mem)
	}
	return CommandReply{Text: text.String()}
}

func (c Commands) refreshMemory(ctx context.Context, r CommandRequest) CommandReply {
	if err := c.Agent.RefreshSessionPinnedMemory(ctx, r.SessionID); err != nil {
		c.Logger.Warn("could not refresh pinned memory", map[string]any{"session_id": r.SessionID, "error": err.Error()})
		return r.reply(locale.MemoryRefreshFailed)
	}
	return r.reply(locale.MemoryRefreshed)
}

func (c Commands) remember(ctx context.Context, r CommandRequest) CommandReply {
	if r.Args == "" {
		return r.reply(locale.RememberUsage)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := c.Agent.GetMemoryManager().Save(scheduler.WithSession(ctx, r.SessionID), r.Args); err != nil {
		return CommandReply{Text: r.text(locale.RememberFailed) + err.Error()}
	}
	return CommandReply{Text: fmt.Sprintf(r.text(locale.RememberDone), r.Args)}
}

func (c Commands) learn(ctx context.Context, r CommandRequest) CommandReply {
	saved, purged, err := c.Agent.LearnFromSession(ctx, r.SessionID, r.Args, r.Language)
	if err != nil {
		return CommandReply{Text: r.text(locale.LearnFailed) + err.Error()}
	}
	text := r.text(locale.LearnTitle)
	if len(saved) > 0 {
		text += strings.Join(saved, "\n")
	} else {
		text += r.text(locale.LearnEmpty)
	}
	if purged > 0 {
		text += fmt.Sprintf(r.text(locale.LearnPurged), purged)
	}
	return CommandReply{Text: text}
}

func (c Commands) status(ctx context.Context, r CommandRequest) CommandReply {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	count, _ := c.Agent.GetSessionStore().GetHistoryCount(ctx, r.SessionID)
	tokens, _ := c.Agent.GetSessionStore().GetSessionEstimatedTokens(ctx, r.SessionID)
	if r.Topic == "" {
		return CommandReply{Text: fmt.Sprintf(r.text(locale.WebStatus), r.SessionID, count, tokens, c.Agent.GetConfig().AutoCompressTokens)}
	}
	status := locale.StatusOff
	if c.Safety != nil && c.Safety.IsEnabled() {
		status = locale.StatusOn
	}
	return CommandReply{Text: fmt.Sprintf(r.text(locale.StatusSummary), r.SessionID, count, tokens, c.Agent.GetConfig().AutoCompressTokens, r.text(status), r.Topic)}
}

func (c Commands) safety(_ context.Context, r CommandRequest) CommandReply {
	if c.Safety == nil || !r.CanManageSafety {
		return r.reply(locale.SafetyUnavailable)
	}
	arg := ""
	if fields := strings.Fields(r.Args); len(fields) > 0 {
		arg = strings.ToLower(fields[0])
	}
	switch arg {
	case "on", "enable", "1":
		c.Safety.SetEnabled(true)
		return r.reply(locale.SafetyEnabled)
	case "off", "disable", "0":
		c.Safety.SetEnabled(false)
		return r.reply(locale.SafetyDisabled)
	}
	status := locale.SafetyOff
	if c.Safety.IsEnabled() {
		status = locale.SafetyOn
	}
	return CommandReply{Text: fmt.Sprintf(r.text(locale.SafetySummary), r.text(status), len(c.Safety.ListPending()))}
}

func (c Commands) approve(ctx context.Context, r CommandRequest) CommandReply {
	return c.decide(ctx, r, true)
}
func (c Commands) reject(ctx context.Context, r CommandRequest) CommandReply {
	return c.decide(ctx, r, false)
}

func (c Commands) decide(_ context.Context, r CommandRequest, approve bool) CommandReply {
	usage, failed, done := locale.RejectUsage, locale.RejectFailed, locale.RejectDone
	if approve {
		usage, failed, done = locale.ApproveUsage, locale.ApproveFailed, locale.ApproveDone
	}
	args := strings.Fields(r.Args)
	if c.Safety == nil || !r.CanManageSafety || len(args) == 0 {
		return r.reply(usage)
	}
	decide := c.Safety.Decide
	if r.WaitForApproval {
		decide = c.Safety.DecideWeb
	}
	req, err := decide(args[0], r.SessionID, approve)
	if err != nil {
		return CommandReply{Text: r.text(failed) + err.Error()}
	}
	return CommandReply{Text: fmt.Sprintf(r.text(done), req.ID), Decision: req}
}

func (c Commands) prompt(ctx context.Context, r CommandRequest) CommandReply {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	inspection, err := c.Agent.InspectSessionPrompt(agent.WithSessionLanguage(ctx, r.Language), r.SessionID, "")
	if err != nil {
		return CommandReply{Text: r.text(locale.PromptFailed) + err.Error()}
	}
	return CommandReply{Text: fmt.Sprintf(r.text(locale.PromptSummary), inspection.TotalEstimatedTokens, inspection.CacheableTokens, inspection.CacheRatioPercentage, inspection.DynamicTokens, len(inspection.Sections))}
}

func (c Commands) title(ctx context.Context, r CommandRequest) CommandReply {
	title, err := c.Agent.GenerateSessionTitle(ctx, r.SessionID)
	if err != nil {
		return CommandReply{Text: r.text(locale.WebFailedToGenerateAiTitle) + err.Error()}
	}
	return CommandReply{Text: fmt.Sprintf("**%s** «%s»", r.text(locale.WebSessionTitleUpdatedWithAi), title)}
}
