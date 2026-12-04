package transport

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/attachments"
	"github.com/onionj/lili-agent/internal/locale"
	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/logger"
)

// Ingress is the entry point an adapter receives when the server starts it.
// Supply authenticated messages only, with session IDs scoped to the adapter.
type Ingress interface {
	Submit(Incoming, Presenter)
	Decide(Incoming, Presenter, string, bool) (*safety.ApprovalRequest, error)
}

type Incoming struct {
	Turn
	SessionID       string
	HistoryScope    string
	BotName         string
	Text            string
	Files           []ReceiveFile
	CanManageSafety bool
}

// Presenter represents one inbound conversation. Implementations translate
// these operations to platform messages, interactions, or upload APIs.
type Presenter interface {
	Typing(context.Context) (stop func())
	Progress(context.Context, ChatEvent) error
	Approval(context.Context, *safety.ApprovalRequest)
	Decision(context.Context, *safety.ApprovalRequest)
	Whiteboard(context.Context, *tools.WhiteboardResult)
	Reply(context.Context, string)
	Answer(context.Context, string)
	File(context.Context, *os.File, os.FileInfo, *agent.ChatFile) error
	Close(interrupted bool)
}

type Gateway struct {
	Chat
	ChannelID   string
	Logger      *logger.Logger
	Workspace   string
	Transcriber func() attachments.Transcriber
	inbox       Inbox[inboundView]
}

type inboundView struct {
	Incoming
	Presenter
}

func (g *Gateway) valid(in Incoming) bool {
	return in.SessionID != "" && in.Destination.Chat != "" &&
		(g.ChannelID == "" || in.Destination.Channel == g.ChannelID)
}

func (g *Gateway) language(in Incoming) string {
	if in.Language != "" {
		return in.Language
	}
	return g.Agent.GetConfig().DefaultLanguage
}

func (g *Gateway) Submit(in Incoming, view Presenter) {
	if !g.valid(in) || (!agent.HasMessageText(in.Text) && len(in.Files) == 0) {
		return
	}
	parsed := ParseInput(in.Text, len(in.Files) > 0)
	if parsed.Target != "" && (in.BotName == "" || !strings.EqualFold(parsed.Target, in.BotName)) {
		return
	}
	in.Language = g.language(in)
	work := Delivery[inboundView]{
		Turn: in.Turn, Text: parsed.Text, Files: in.Files, Command: parsed.Command, Args: parsed.Args,
		View: inboundView{Incoming: in, Presenter: view},
	}
	ctx := context.Background()
	if parsed.Hint {
		reply := g.commands().Hint(g.commandRequest(in.SessionID, work))
		go view.Reply(ctx, reply.Text)
		return
	}
	if parsed.Command.Immediate {
		// Stop changes the inbox before the adapter admits its next update.
		reply := g.commands().Execute(work.Turn.Context(ctx), work.Command, g.commandRequest(in.SessionID, work))
		go g.sendCommandReply(ctx, work, reply)
		return
	}
	g.inbox.Submit(ctx, in.SessionID, work, g.run)
}

func (g *Gateway) commands() Commands {
	return Commands{Agent: g.Agent, Safety: g.Safety, Logger: g.Logger}
}

func (g *Gateway) commandRequest(id string, work Delivery[inboundView]) CommandRequest {
	in := work.View.Incoming
	ask := "/ask"
	if in.BotName != "" {
		ask += "@" + in.BotName
	}
	return CommandRequest{
		SessionID: id, Args: work.Args, Language: work.Turn.Language,
		Topic: work.Turn.Destination.Topic, AskExample: ask, CanManageSafety: in.CanManageSafety,
		Busy: func() bool { return g.inbox.Busy(id) },
		Stop: func() bool { return g.inbox.Stop(id, g.Agent.CancelSession) },
	}
}

func (g *Gateway) sendCommandReply(ctx context.Context, work Delivery[inboundView], reply CommandReply) {
	work.View.Reply(ctx, reply.Text)
	if reply.Decision != nil {
		go g.reportDecision(work.View.Incoming, work.View.Presenter, reply.Decision)
	}
}

// Decide is used by native approval buttons after authenticating the operator.
func (g *Gateway) Decide(in Incoming, view Presenter, id string, approve bool) (*safety.ApprovalRequest, error) {
	if !g.valid(in) || g.Safety == nil || !in.CanManageSafety {
		return nil, errors.New("approval is unavailable")
	}
	req, err := g.Safety.Decide(id, in.SessionID, approve)
	if err != nil {
		return nil, err
	}
	view.Decision(in.Turn.Context(context.Background()), req)
	go g.reportDecision(in, view, req)
	return req, nil
}

func (g *Gateway) reportDecision(in Incoming, view Presenter, req *safety.ApprovalRequest) {
	ctx, cancel := context.WithTimeout(in.Turn.Context(context.Background()), 60*time.Second)
	defer cancel()
	if req.ToolName != "file_ops" {
		stop := view.Typing(ctx)
		defer stop()
	}
	text := g.ReportDecision(ctx, in.SessionID, g.language(in), req, g.Logger)
	if strings.TrimSpace(text) != "" {
		view.Reply(ctx, text)
	}
}

func (g *Gateway) run(ctx context.Context, id string, work Delivery[inboundView]) {
	view := work.View.Presenter
	if work.Command.Name != "" {
		if work.Command.ShowsProgress {
			stop := view.Typing(ctx)
			defer stop()
		}
		g.sendCommandReply(ctx, work, g.commands().Execute(ctx, work.Command, g.commandRequest(id, work)))
		return
	}

	interrupted := false
	defer func() { view.Close(interrupted || ctx.Err() != nil) }()
	stop := sync.OnceFunc(view.Typing(ctx))
	defer stop()
	text := func(m *locale.Message) string { return locale.Text(work.Turn.Language, m) }
	received, err := ReceiveAttachments(ctx, g.Workspace, work.Files)
	if err != nil {
		if ctx.Err() == nil {
			message := locale.AttachmentFailed
			if errors.Is(err, attachments.ErrTooLarge) || errors.Is(err, attachments.ErrTooMany) {
				message = locale.AttachmentTooLarge
			}
			view.Reply(ctx, text(message))
		}
		return
	}
	input := attachments.TurnInput{Files: received, Workspace: g.Workspace}
	if len(received) > 0 && g.Transcriber != nil {
		input.Transcriber = g.Transcriber()
	}
	ctx = tools.WithChatSessionHistory(ctx, work.View.HistoryScope)
	ctx = agent.WithBackgroundReview(ctx)
	resp, err := g.Run(ctx, id, work.Text, input, func(event ChatEvent) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := view.Progress(ctx, event); err != nil {
			return err
		}
		if event.Approval != nil {
			view.Approval(ctx, event.Approval)
		}
		if event.Output.Board != nil {
			view.Whiteboard(ctx, event.Output.Board)
		}
		return nil
	})
	stop()
	if ctx.Err() != nil {
		return
	}
	if resp != nil && resp.Interrupted {
		interrupted = true
		return
	}
	if err != nil {
		g.Logger.Error("channel turn failed", map[string]any{"session_id": id, "error": err.Error()})
		view.Reply(ctx, text(locale.ChatFailed)+err.Error())
		return
	}
	reply := strings.TrimSpace(resp.Content)
	if reply == "" {
		reply = text(locale.ChatEmpty)
	}
	view.Answer(ctx, reply)
	DeliverFiles(ctx, g.Workspace, resp, func(file *os.File, info os.FileInfo, output *agent.ChatFile) error {
		return view.File(ctx, file, info, output)
	}, func(err error) {
		g.Logger.Warn("could not deliver channel file", map[string]any{"error": err.Error()})
		view.Reply(ctx, text(locale.FileSendFailed))
	})
	g.Agent.CompleteBackgroundReview(ctx, resp)
}
