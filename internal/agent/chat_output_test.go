package agent

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAttachmentOutputMatchesLiveAndHistory(t *testing.T) {
	file := ToolExecutionRecord{Name: "send_file", Arguments: `{"path":"exports/a.png"}`, Result: `{"success":true,"file_name":"a.png","caption":"diagram"}`}
	event := AgentEvent{Type: EventToolResult, ToolName: file.Name, ToolArgs: file.Arguments, ToolResult: file.Result}
	require.Equal(t, file.Output(), event.Output())
	require.Equal(t, "exports/a.png", event.Output().File.WorkspacePath)
	require.True(t, file.Output().File.IsImage())
	file.Arguments = `{"path":"bad","path":42}`
	require.Empty(t, file.Output().File.WorkspacePath)
	event.Type = EventToolCall
	require.Nil(t, event.Output().File)
	file.Result = `{"success":false,"file_name":"a.png"}`
	require.Nil(t, file.Output().File)
}
