package safety

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"sync"
	"time"

	"github.com/google/uuid"
)

type ApprovalStatus string

const (
	StatusPending  ApprovalStatus = "pending"
	StatusApproved ApprovalStatus = "approved"
	StatusRejected ApprovalStatus = "rejected"
)

const ApprovalTimeout = 2 * time.Minute

type Execution struct {
	Session        string
	Language       string
	TimeoutSeconds int
	Web            bool
	FileIdentity   string
}

type approvalContextKey struct{}
type webApprovalContextKey struct{}

func WithWebApprovalRequests(ctx context.Context) context.Context {
	return context.WithValue(ctx, webApprovalContextKey{}, true)
}

func IsWebApprovalRequest(ctx context.Context) bool {
	return ctx.Value(webApprovalContextKey{}) == true
}

// WithApproval attaches the operator decision to its single follow-up turn.
func WithApproval(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, approvalContextKey{}, id)
}

type ApprovalRequest struct {
	Execution Execution `json:"-"`
	consumed  bool
	decided   chan struct{}
	ID        string         `json:"id"`
	ToolName  string         `json:"tool_name"`
	Command   string         `json:"command"`
	Reason    string         `json:"reason"`
	Status    ApprovalStatus `json:"status"`
	CreatedAt time.Time      `json:"created_at"`
	ExpiresAt time.Time      `json:"expires_at"`
}

type Manager struct {
	onWebChange func(string)
	enabled     bool
	patterns    []*regexp.Regexp
	reasons     []string
	pending     map[string]ApprovalRequest
	mu          sync.RWMutex
}

func NewManager(enabled bool) *Manager {
	m := &Manager{
		enabled: enabled,
		pending: make(map[string]ApprovalRequest),
	}

	// Register dangerous command heuristics
	m.addPattern(`(?i)\brm\s+-[a-z]*[rf]`, "دستور حذف بازگشتی یا اجباری فایل‌ها (rm -rf / rm -r)")
	m.addPattern(`(?i)\b(mkfs|fdisk|parted)\b`, "دستور تغییر پارتیشن یا فرمت حافظه (mkfs/fdisk)")
	m.addPattern(`(?i)\bdd\s+if=`, "دستور بازنویسی مستقیم دیسک (dd if=)")
	m.addPattern(`(?i)\bchmod\s+-R\s+(777|000)\b`, "تغییر دسترسی ناامن یا قفل کامل فایل‌ها (chmod -R)")
	m.addPattern(`(?i)\bsudo\s+`, "درخواست دسترسی ریشه یا ادمین (sudo)")
	m.addPattern(`(?i)\b(shutdown|reboot|init\s+0)\b`, "دستور خاموش یا ریبوت کردن سیستم")
	m.addPattern(`(?i)\bkill\s+-9\s+1\b`, "دستور متوقف کردن پروسس مادر سیستم")
	m.addPattern(`(?i):\(\)\s*\{\s*:\|:&\s*\};:`, "اسکریپت مخرب فورک‌بمب (Fork Bomb)")
	m.addPattern(`(?i)\bDROP\s+(TABLE|DATABASE)\b`, "دستور حذف جدول یا دیتابیس در SQL")
	m.addPattern(`(?i)\bDELETE\s+FROM\s+[a-zA-Z_]+\s*;`, "دستور پاکسازی کل رکوردهای جدول بدون شرط WHERE")
	m.addPattern(`(?i)curl\s+[^|]+\|\s*(bash|sh)`, "اجرای مستقیم اسکریپت اینترنتی در شل بدون بررسی")

	return m
}

func (m *Manager) addPattern(pattern, reason string) {
	re := regexp.MustCompile(pattern)
	m.patterns = append(m.patterns, re)
	m.reasons = append(m.reasons, reason)
}

// OnWebChange wakes panel clients when an approval becomes actionable or is resolved.
func (m *Manager) OnWebChange(fn func(string)) { m.mu.Lock(); defer m.mu.Unlock(); m.onWebChange = fn }

func (m *Manager) IsEnabled() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.enabled
}

func (m *Manager) SetEnabled(enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.enabled = enabled
}

// CheckSafety checks if code/command contains a destructive pattern
func (m *Manager) CheckSafety(cmd string) (bool, string) {
	if !m.IsEnabled() {
		return false, ""
	}

	for i, re := range m.patterns {
		if re.MatchString(cmd) {
			return true, m.reasons[i]
		}
	}
	return false, ""
}

// CreatePending registers a command awaiting user decision
func (m *Manager) CreatePending(toolName, command, reason string, execution Execution) *ApprovalRequest {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	maps.DeleteFunc(m.pending, func(_ string, req ApprovalRequest) bool {
		return !now.Before(req.ExpiresAt)
	})
	req := ApprovalRequest{
		ID:        uuid.NewString(),
		ToolName:  toolName,
		Execution: execution,
		Command:   command,
		Reason:    reason,
		Status:    StatusPending,
		CreatedAt: now.UTC(),
		ExpiresAt: now.Add(ApprovalTimeout),
	}
	if execution.Web {
		req.decided = make(chan struct{})
	}
	m.pending[req.ID] = req
	if execution.Web && m.onWebChange != nil {
		m.onWebChange(execution.Session)
	}
	return &req
}

func (m *Manager) Get(id string) (*ApprovalRequest, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	req, ok := m.pending[id]
	if !ok || !time.Now().Before(req.ExpiresAt) {
		return nil, false
	}
	return &req, true
}

func (m *Manager) Decide(id, session string, approve bool) (*ApprovalRequest, error) {
	return m.decide(id, session, approve, false)
}

func (m *Manager) DecideWeb(id, session string, approve bool) (*ApprovalRequest, error) {
	return m.decide(id, session, approve, true)
}

func (m *Manager) decide(id, session string, approve, web bool) (*ApprovalRequest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	req, ok := m.pending[id]
	if !ok || req.Execution.Session != session || req.Execution.Web != web {
		return nil, fmt.Errorf("approval request %s not found", id)
	}

	if !time.Now().Before(req.ExpiresAt) {
		return nil, fmt.Errorf("approval request %s expired", id)
	}
	if req.Status != StatusPending {
		return nil, fmt.Errorf("approval request %s already %s", id, req.Status)
	}
	if approve {
		req.Status = StatusApproved
	} else {
		req.Status = StatusRejected
	}
	m.pending[id] = req
	if req.decided != nil {
		close(req.decided)
		if m.onWebChange != nil {
			m.onWebChange(session)
		}
	}
	return &req, nil
}

var ErrRejected = errors.New("Safety request rejected")
var ErrExpired = errors.New("Safety approval expired")

// WaitWeb keeps the original tool call suspended until the operator decides.
func (m *Manager) WaitWeb(ctx context.Context, req *ApprovalRequest) error {
	timer := time.NewTimer(time.Until(req.ExpiresAt))
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	case <-req.decided:
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	current, ok := m.pending[req.ID]
	if err := ctx.Err(); err != nil {
		delete(m.pending, req.ID)
		return err
	}
	if !ok || !time.Now().Before(req.ExpiresAt) {
		delete(m.pending, req.ID)
		return ErrExpired
	}
	if current.Status != StatusApproved {
		delete(m.pending, req.ID)
		return ErrRejected
	}
	return nil
}

func (m *Manager) ListPending() []*ApprovalRequest {
	m.mu.RLock()
	defer m.mu.RUnlock()

	now := time.Now()
	var list []*ApprovalRequest
	for _, req := range m.pending {
		if req.Status == StatusPending && now.Before(req.ExpiresAt) {
			list = append(list, &req)
		}
	}
	return list
}

// ConsumeApproval permits the exact operation once in the operator's follow-up turn.
func (m *Manager) ConsumeApproval(ctx context.Context, toolName, command string, execution Execution) bool {
	id, ok := ctx.Value(approvalContextKey{}).(string)
	if !ok || execution.Session == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	req, ok := m.pending[id]
	if !ok || !time.Now().Before(req.ExpiresAt) || req.Status != StatusApproved || req.consumed || req.ToolName != toolName || req.Command != command || req.Execution != execution {
		return false
	}
	req.consumed = true
	m.pending[id] = req
	return true
}
