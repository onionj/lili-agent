package transport_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/attachments"
	"github.com/onionj/lili-agent/internal/channel"
	"github.com/onionj/lili-agent/internal/prompt"
	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/internal/transport"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

type conversationModel struct {
	started chan struct{}
	request chan llm.ChatRequest
}

func (m conversationModel) ListModels(context.Context) ([]string, error) { return nil, nil }

func (m conversationModel) Chat(context.Context, llm.ChatRequest) (*llm.ChatResponse, error) {
	return modelMessage("Fixture title"), nil
}

func (m conversationModel) ChatStream(ctx context.Context, req llm.ChatRequest, _ func(*llm.StreamChunk) error) (*llm.ChatResponse, error) {
	last := req.Messages[len(req.Messages)-1]
	switch {
	case strings.HasSuffix(last.Content, "Start a task"):
		close(m.started)
		<-ctx.Done()
		return nil, ctx.Err()
	case last.Role == llm.RoleTool:
		return modelMessage("Here is the report."), nil
	default:
		m.request <- req
		resp := modelMessage("")
		resp.Choices[0].Message.ToolCalls = []llm.ToolCall{{
			ID: "deliver-report", Type: "function", Function: llm.ToolCallFunction{Name: "send_file", Arguments: `{"path":"report.txt"}`},
		}}
		return resp, nil
	}
}

func modelMessage(text string) *llm.ChatResponse {
	return &llm.ChatResponse{Choices: []llm.Choice{{Message: llm.Message{Role: llm.RoleAssistant, Content: text}}}}
}

func TestAdapterReceivesAttachmentAndDeliversFileAfterSteering(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	workspace := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "report.txt"), []byte("channel result"), 0600))
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "history.db"))
	require.NoError(t, err)
	defer db.Close()
	store, err := agent.NewSessionStore(db)
	require.NoError(t, err)
	memory, err := tools.NewMemoryManager(db)
	require.NoError(t, err)
	registry := tools.NewRegistry()
	registry.Register(tools.NewSendFileTool(workspace))
	model := conversationModel{started: make(chan struct{}), request: make(chan llm.ChatRequest, 1)}
	log := logger.NewDefault()
	ag := agent.NewAgent(model, registry, prompt.NewManager(""), memory, store, log)
	gateway := &transport.Gateway{Chat: transport.Chat{Agent: ag}, ChannelID: "test", Workspace: workspace, Logger: log}
	var ingress transport.Ingress = gateway
	in := transport.Incoming{
		Turn:      transport.Turn{Destination: channel.Destination{Channel: "test", Chat: "room", Topic: "discussion"}, Origin: "test channel", Language: "en"},
		SessionID: "test:room:topic:discussion",
		Text:      "Start a task",
	}
	first := newFixtureView()
	ingress.Submit(in, first)

	select {
	case <-model.started:
	case <-ctx.Done():
		t.Fatal("first turn did not reach model")
	}
	hint := newFixtureView()
	in.Text = "?"
	ingress.Submit(in, hint)
	select {
	case reply := <-hint.replies:
		require.Contains(t, reply, "previous")
	case <-ctx.Done():
		t.Fatal("gateway did not acknowledge the busy conversation")
	}
	second := newFixtureView()
	in.Text = "Use this attachment and send a report."
	in.Files = []transport.ReceiveFile{func(context.Context) (attachments.Received, error) {
		return attachments.Save(workspace, attachments.Input{Name: "input.txt", Body: strings.NewReader("attachment fixture")}, 1024)
	}}
	ingress.Submit(in, second)
	select {
	case interrupted := <-first.closed:
		require.True(t, interrupted)
	case <-ctx.Done():
		t.Fatal("first turn was not interrupted")
	}
	select {
	case followup := <-model.request:
		wire, err := json.Marshal(followup.Messages)
		require.NoError(t, err)
		require.Contains(t, string(wire), "input.txt")
	case <-ctx.Done():
		t.Fatal("model did not receive attachment metadata")
	}
	select {
	case interrupted := <-second.closed:
		require.False(t, interrupted)
		require.Equal(t, "Here is the report.", <-second.replies)
		require.Equal(t, "channel result", second.file)
		require.Equal(t, in.Destination, second.destination)
	case <-ctx.Done():
		t.Fatal("presenter did not receive the response and file")
	}
	command := newFixtureView()
	in.Text, in.Files = "/reset", nil
	ingress.Submit(in, command)
	select {
	case reply := <-command.replies:
		require.Contains(t, reply, "cleared")
	case <-ctx.Done():
		t.Fatal("gateway did not execute the command")
	}
}

type fixtureView struct {
	closed      chan bool
	replies     chan string
	file        string
	destination channel.Destination
}

func newFixtureView() *fixtureView {
	return &fixtureView{closed: make(chan bool, 1), replies: make(chan string, 2)}
}
func (*fixtureView) Typing(context.Context) func()                       { return func() {} }
func (*fixtureView) Progress(context.Context, transport.ChatEvent) error { return nil }
func (*fixtureView) Approval(context.Context, *safety.ApprovalRequest)   {}
func (*fixtureView) Decision(context.Context, *safety.ApprovalRequest)   {}
func (*fixtureView) Whiteboard(context.Context, *tools.WhiteboardResult) {}
func (v *fixtureView) Reply(_ context.Context, text string)              { v.replies <- text }
func (v *fixtureView) Answer(ctx context.Context, text string)           { v.Reply(ctx, text) }
func (v *fixtureView) File(ctx context.Context, f *os.File, _ os.FileInfo, _ *agent.ChatFile) error {
	file, err := io.ReadAll(f)
	v.file = string(file)
	v.destination = channel.DestinationFromContext(ctx)
	return err
}
func (v *fixtureView) Close(interrupted bool) { v.closed <- interrupted }
