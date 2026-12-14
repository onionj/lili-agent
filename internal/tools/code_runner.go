package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/scheduler"
)

type CodeRunnerTool struct {
	workspaceDir  string
	timeout       time.Duration
	safetyManager *safety.Manager
}

func NewCodeRunnerTool(workspaceDir string, timeout time.Duration, safetyMgr ...*safety.Manager) *CodeRunnerTool {
	if workspaceDir == "" {
		workspaceDir = "workspace"
	}
	_ = os.MkdirAll(workspaceDir, 0755)

	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	var sm *safety.Manager
	if len(safetyMgr) > 0 {
		sm = safetyMgr[0]
	}

	return &CodeRunnerTool{
		workspaceDir:  workspaceDir,
		timeout:       timeout,
		safetyManager: sm,
	}
}

func (t *CodeRunnerTool) Name() string {
	return "run_code"
}

func (t *CodeRunnerTool) Description() string {
	return "Executes Python or Bash code in a local workspace. Use this to perform calculations, algorithms, verify code, process data files, or run utilities. Always prefer writing self-contained scripts with output printed to stdout."
}

func (t *CodeRunnerTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"language": map[string]any{
				"type":        "string",
				"enum":        []string{"python", "bash", "sh"},
				"description": "Programming language to execute (default: python)",
			},
			"code": map[string]any{
				"type":        "string",
				"description": "Source code to execute",
			},
			"timeout_seconds": map[string]any{
				"type":        "integer",
				"description": "Optional custom execution timeout in seconds (up to 300s). Agent can set this for long computations or scraping.",
			},
		},
		"required": []string{"code"},
	}
}

type codeArgs struct {
	Language       string `json:"language"`
	Code           string `json:"code"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

type CodeExecutionResult struct {
	Success      bool   `json:"success"`
	ExitCode     int    `json:"exit_code"`
	Stdout       string `json:"stdout"`
	Stderr       string `json:"stderr,omitempty"`
	DurationMs   int64  `json:"duration_ms"`
	ErrorMessage string `json:"error,omitempty"`
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
	ctx context.Context
}

func (b *limitedBuffer) Write(p []byte) (n int, err error) {
	if len(p) > 0 && b.ctx != nil {
		scheduler.ReportProgress(b.ctx)
	}
	n = len(p)
	remaining := b.max - b.buf.Len()
	if remaining <= 0 {
		return len(p), nil // drop overflow to prevent memory leak
	}
	if len(p) > remaining {
		p = p[:remaining]
	}
	_, err = b.buf.Write(p)
	return n, err
}

func (b *limitedBuffer) String() string {
	return b.buf.String()
}

func (t *CodeRunnerTool) Execute(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	var args codeArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}

	if strings.TrimSpace(args.Code) == "" {
		return nil, errors.New("code cannot be empty")
	}

	lang := strings.ToLower(strings.TrimSpace(args.Language))
	if lang == "" {
		lang = "python"
	}

	// Verify command safety if safety manager is enabled
	if t.safetyManager != nil {
		execution := safety.Execution{Session: scheduler.SessionFromContext(ctx), Language: lang, TimeoutSeconds: args.TimeoutSeconds, Web: safety.IsWebApprovalRequest(ctx)}
		if isDangerous, reason := t.safetyManager.CheckSafety(args.Code); isDangerous && !t.safetyManager.ConsumeApproval(ctx, t.Name(), args.Code, execution) {
			req := t.safetyManager.CreatePending(t.Name(), args.Code, reason, execution)
			if req.Execution.Web {
				if err := t.safetyManager.WaitWeb(ctx, req); err != nil {
					return nil, err
				}
				return t.ExecuteApproved(ctx, req)
			}

			return map[string]any{
				"status":              "requires_user_approval",
				"approval_request_id": req.ID,
				"approval_expires_at": req.ExpiresAt.UTC(),
				"warning":             "دستور حاوی عملیات بالقوه خطرناک یا مخرب شناسایی شد و نیاز به تأیید کاربر دارد.",
				"danger_reason":       reason,
				"command":             args.Code,
				"instruction":         "اجرای این دستور متوقف شد. این هشدار را به کاربر اطلاع دهید و درخواست تأیید یا رویکرد جایگزین بخواهید. تأیید فقط تا زمان انقضای درخواست معتبر است.",
			}, nil
		}
	}

	return t.run(ctx, args, lang)
}

// ExecuteApproved runs the recorded web command after consuming its exact, live approval.
func (t *CodeRunnerTool) ExecuteApproved(ctx context.Context, req *safety.ApprovalRequest) (any, error) {
	if t.safetyManager == nil || !req.Execution.Web ||
		!t.safetyManager.ConsumeApproval(safety.WithApproval(ctx, req.ID), t.Name(), req.Command, req.Execution) {
		return nil, errors.New("approval is no longer valid")
	}
	return t.run(ctx, codeArgs{
		Language: req.Execution.Language, Code: req.Command, TimeoutSeconds: req.Execution.TimeoutSeconds,
	}, req.Execution.Language)
}

func (t *CodeRunnerTool) run(ctx context.Context, args codeArgs, lang string) (any, error) {
	execTimeout := t.timeout
	if scriptTimeout, direct := scheduler.DirectScriptTimeout(ctx); direct {
		execTimeout = scriptTimeout
	} else if args.TimeoutSeconds > 0 {
		if args.TimeoutSeconds > 300 {
			args.TimeoutSeconds = 300
		}
		execTimeout = time.Duration(args.TimeoutSeconds) * time.Second
	} else if execTimeout <= 0 {
		execTimeout = 60 * time.Second
	}

	timeoutCtx, cancel := context.WithTimeout(ctx, execTimeout)
	defer cancel()

	var cmd *exec.Cmd
	var tempFile string

	switch lang {
	case "python", "py", "python3":
		tempDir := filepath.Join(os.TempDir(), "lili-code-temp")
		_ = os.MkdirAll(tempDir, 0755)
		tempFile = filepath.Join(tempDir, fmt.Sprintf("tmp_%d.py", time.Now().UnixNano()))
		if err := os.WriteFile(tempFile, []byte(args.Code), 0644); err != nil {
			return nil, fmt.Errorf("failed to write script: %w", err)
		}
		defer os.Remove(tempFile)

		// Check python3 or python
		pyBin := "python3"
		if _, err := exec.LookPath("python3"); err != nil {
			pyBin = "python"
		}
		cmd = exec.CommandContext(timeoutCtx, pyBin, tempFile)

	case "bash", "sh":
		cmd = exec.CommandContext(timeoutCtx, "bash", "-c", args.Code)

	default:
		return nil, fmt.Errorf("unsupported language '%s', use python or bash", lang)
	}

	cmd.Dir = t.workspaceDir
	// Browser credentials are private to the panel and browser client.
	cmd.Env = slices.DeleteFunc(cmd.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return key == "LILI_BROWSER_TOKEN" || key == "PINCHTAB_TOKEN"
	})
	cmd.WaitDelay = time.Second // Bound pipe cleanup if a descendant outlives the command.

	// Process group isolation: kill entire process group on timeout to prevent zombie leaks
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	// Memory-safe buffers (max 512KB stdout, 256KB stderr to prevent OOM on infinite prints)
	stdout := &limitedBuffer{max: 512 * 1024, ctx: ctx}
	stderr := &limitedBuffer{max: 256 * 1024, ctx: ctx}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	startTime := time.Now()
	var runErr error

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("failed to start process: %w", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	select {
	case <-timeoutCtx.Done():
		if cmd.Process != nil {
			// Kill whole process group
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		runErr = timeoutCtx.Err()
		<-done
	case runErr = <-done:
	}

	duration := time.Since(startTime)

	result := CodeExecutionResult{
		Success:    runErr == nil,
		ExitCode:   0,
		Stdout:     SmartTruncate(strings.TrimSpace(stdout.String()), 4000),
		Stderr:     SmartTruncate(strings.TrimSpace(stderr.String()), 2000),
		DurationMs: duration.Milliseconds(),
	}

	if runErr != nil {
		if timeoutCtx.Err() == context.DeadlineExceeded || runErr == context.DeadlineExceeded {
			result.ErrorMessage = fmt.Sprintf("Execution timed out after %s", execTimeout)
			result.ExitCode = -1
		} else if exitErr, ok := runErr.(*exec.ExitError); ok {
			result.ExitCode = exitErr.ExitCode()
			result.ErrorMessage = fmt.Sprintf("Command exited with code %d", exitErr.ExitCode())
		} else {
			result.ErrorMessage = runErr.Error()
			result.ExitCode = 1
		}
	}

	return result, nil
}
