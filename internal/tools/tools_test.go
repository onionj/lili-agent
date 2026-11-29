package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCodeRunnerTool_Python(t *testing.T) {
	tempDir := t.TempDir()
	runner := NewCodeRunnerTool(tempDir, 10*time.Second)

	args := json.RawMessage(`{"language": "python", "code": "print(2 + 2)"}`)
	res, err := runner.Execute(context.Background(), args)

	require.NoError(t, err)
	execRes, ok := res.(CodeExecutionResult)
	require.True(t, ok)
	assert.True(t, execRes.Success)
	assert.Equal(t, "4", execRes.Stdout)
	assert.Equal(t, 0, execRes.ExitCode)
}

func TestCodeRunnerTool_Bash(t *testing.T) {
	tempDir := t.TempDir()
	runner := NewCodeRunnerTool(tempDir, 10*time.Second)

	args := json.RawMessage(`{"language": "bash", "code": "echo 'lili-agent'"}`)
	res, err := runner.Execute(context.Background(), args)

	require.NoError(t, err)
	execRes, ok := res.(CodeExecutionResult)
	require.True(t, ok)
	assert.True(t, execRes.Success)
	assert.Equal(t, "lili-agent", execRes.Stdout)
}

func TestFileOpsTool(t *testing.T) {
	tempDir := t.TempDir()
	fileOps := NewFileOpsTool(tempDir)

	// Write
	writeArgs := json.RawMessage(`{"action": "write", "path": "hello.txt", "content": "hello world"}`)
	_, err := fileOps.Execute(context.Background(), writeArgs)
	require.NoError(t, err)

	// Read
	readArgs := json.RawMessage(`{"action": "read", "path": "hello.txt"}`)
	readRes, err := fileOps.Execute(context.Background(), readArgs)
	require.NoError(t, err)
	m := readRes.(map[string]any)
	assert.Equal(t, "hello world", m["content"])

	// List
	listArgs := json.RawMessage(`{"action": "list", "path": "."}`)
	listRes, err := fileOps.Execute(context.Background(), listArgs)
	require.NoError(t, err)
	listMap := listRes.(map[string]any)
	assert.Contains(t, listMap["entries"], "hello.txt")
}

func TestSmartTruncate(t *testing.T) {
	short := "Hello world"
	assert.Equal(t, short, SmartTruncate(short, 100))

	long := ""
	for i := 0; i < 100; i++ {
		long += "Line of content here. "
	}
	truncated := SmartTruncate(long, 400)
	assert.Contains(t, truncated, "[Truncated")
	assert.True(t, len(truncated) <= 450)
	assert.Equal(t, long[:20], truncated[:20])
}

func TestSmartTruncateKeepsUnicodeCharactersIntact(t *testing.T) {
	truncated := SmartTruncate(strings.Repeat("س", 500), 404)

	require.True(t, utf8.ValidString(truncated))
	assert.Contains(t, truncated, "[Truncated")
	assert.LessOrEqual(t, len(truncated), 404)
}

func TestFileOpsPaginatesAtUTF8Boundary(t *testing.T) {
	tool := NewFileOpsTool(t.TempDir())
	ctx := context.Background()
	_, err := tool.Execute(ctx, json.RawMessage(`{"action":"write","path":"fa.txt","content":"abcسلام"}`))
	require.NoError(t, err)
	first, err := tool.Execute(ctx, json.RawMessage(`{"action":"read","path":"fa.txt","limit_bytes":4}`))
	require.NoError(t, err)
	page := first.(map[string]any)
	require.Equal(t, "abc", page["content"])
	require.EqualValues(t, 3, page["next_offset_bytes"])
	second, err := tool.Execute(ctx, json.RawMessage(`{"action":"read","path":"fa.txt","offset_bytes":3,"limit_bytes":16}`))
	require.NoError(t, err)
	require.Equal(t, "سلام", second.(map[string]any)["content"])
	require.NotContains(t, second, "next_offset_bytes")
}
