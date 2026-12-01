package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
)

var reviewSecret = regexp.MustCompile(`(?i)(?:gh[pousr]_[a-z0-9]{20,}|github_pat_[a-z0-9_]{20,}|sk-[a-z0-9_-]{16,}|[0-9]{8,}:[a-z0-9_-]{28,}|-----BEGIN [A-Z ]*PRIVATE KEY-----|bearer\s+[a-z0-9._~+/=-]{10,}|(?:api[_ -]?key|password|passwd|jwt[_ -]?secret|bot[_ -]?token|secret)\s*[:=]\s*["']?[a-z0-9_./+~-]{8,})`)

type reviewFact struct {
	Action   string `json:"action"`
	ID       string `json:"id,omitempty"`
	Text     string `json:"text"`
	Evidence string `json:"evidence"`
	Pinned   *bool  `json:"pinned,omitempty"`
}

type reviewSkillPlan struct {
	Name  string                  `json:"name"`
	Edits []tools.ReviewSkillEdit `json:"edits"`
}

type reviewPlan struct {
	Facts []reviewFact     `json:"facts,omitempty"`
	Skill *reviewSkillPlan `json:"skill,omitempty"`
}

type reviewLine struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

type reviewInput struct {
	Conversation  []reviewLine                       `json:"conversation"`
	ToolEvidence  []string                           `json:"tool_evidence,omitempty"`
	ExistingFacts []tools.MemoryItem                 `json:"existing_facts,omitempty"`
	Skills        map[string][]tools.ReviewSkillFile `json:"skills_read_during_chat,omitempty"`
}

func decodeReviewPlan(content string) (reviewPlan, error) {
	var plan reviewPlan
	content = strings.TrimSpace(content)
	if body, ok := strings.CutPrefix(content, "```json\n"); ok && strings.HasSuffix(body, "```") {
		content = strings.TrimSpace(strings.TrimSuffix(body, "```"))
	}
	if len(content) > 16000 || !strings.HasPrefix(content, "{") {
		return plan, errors.New("invalid background review plan")
	}
	decoder := json.NewDecoder(strings.NewReader(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&plan); err != nil {
		return plan, err
	}
	if decoder.Decode(new(any)) != io.EOF || len(plan.Facts) > 4 {
		return plan, errors.New("invalid background review plan limits")
	}
	return plan, nil
}

func reviewExcerpt(text string, maxRunes int) string {
	if reviewSecret.MatchString(text) {
		return ""
	}
	chars := []rune(strings.TrimSpace(text))
	if len(chars) > maxRunes {
		return string(chars[:maxRunes])
	}
	return string(chars)
}

func reviewFileRead(name, args, result string) string {
	if name != "file_ops" {
		return ""
	}
	var call struct {
		Action, Path string
	}
	if json.Unmarshal([]byte(args), &call) != nil || call.Action != "read" {
		return ""
	}
	prefix, ok := strings.CutPrefix(call.Path, "skills/")
	skill, path, split := strings.Cut(prefix, "/")
	if !ok || !split || (path != "SKILL.md" && !strings.HasPrefix(path, "references/")) {
		return ""
	}
	var output struct{ Content *string }
	if json.Unmarshal([]byte(result), &output) != nil || output.Content == nil {
		return ""
	}
	return skill
}

func foregroundReviewWrites(records []ToolExecutionRecord) (memory, skill bool) {
	for _, record := range records {
		if record.Name != "save_memory" && record.Name != "file_ops" {
			continue
		}
		var args struct{ Action, Path string }
		var result struct {
			ID      string
			Success bool
		}
		if json.Unmarshal([]byte(record.Arguments), &args) != nil ||
			json.Unmarshal([]byte(record.Result), &result) != nil {
			continue
		}
		if record.Name == "save_memory" {
			switch args.Action {
			case "", "save", "update", "delete", "pin", "unpin":
				memory = memory || result.ID != ""
			}
		} else if (args.Action == "write" || args.Action == "delete") && result.Success {
			skill = skill || strings.HasPrefix(args.Path, "skills/")
		}
	}
	return memory, skill
}

func (a *Agent) gatherReviewInput(ctx context.Context, turn *reviewCandidate, mode reviewMode, files *tools.FileOpsTool) reviewInput {
	input := reviewInput{Skills: make(map[string][]tools.ReviewSkillFile)}
	appendLine := func(role, text string) {
		if excerpt := reviewExcerpt(text, 650); excerpt != "" {
			input.Conversation = append(input.Conversation, reviewLine{Role: role, Text: excerpt})
		}
	}
	var skills []string
	for _, record := range turn.tools {
		if name := reviewFileRead(record.Name, record.Arguments, record.Result); name != "" {
			skills = append(skills, name)
		}
	}
	history := turn.history[max(0, len(turn.history)-24):]
	results := make(map[string]string)
	for _, msg := range history {
		switch msg.Role {
		case llm.RoleUser, llm.RoleAssistant:
			appendLine(msg.Role, msg.Content)
		case llm.RoleTool:
			results[msg.ToolCallID] = msg.Content
		}
	}
	for i := len(history) - 1; i >= 0; i-- {
		for _, call := range history[i].ToolCalls {
			if name := reviewFileRead(call.Function.Name, call.Function.Arguments, results[call.ID]); name != "" {
				skills = append(skills, name)
			}
		}
	}
	appendLine(llm.RoleUser, turn.user)
	appendLine(llm.RoleAssistant, turn.answer)
	for _, record := range turn.tools[max(0, len(turn.tools)-12):] {
		status := "returned output"
		var result struct {
			Error   *json.RawMessage `json:"error"`
			Success *bool            `json:"success"`
			Status  string           `json:"status"`
		}
		if json.Unmarshal([]byte(record.Result), &result) == nil {
			if result.Error != nil || (result.Success != nil && !*result.Success) || result.Status == "requires_user_approval" {
				status = "failed or needs approval"
			}
		}
		input.ToolEvidence = append(input.ToolEvidence, record.Name+": "+status)
	}
	if mode&memoryReview != 0 {
		facts, _ := a.memoryManager.ListItems(ctx, 20)
		input.ExistingFacts = reviewVisibleFacts(facts)
	}
	if files != nil && mode&skillReview != 0 {
		budget := 12000
		for _, name := range skills {
			if len(input.Skills) == 2 || ctx.Err() != nil {
				break
			}
			if _, seen := input.Skills[name]; seen {
				continue
			}
			baseline, err := files.ReviewSkill(name)
			if err != nil {
				continue
			}
			// A patch must be grounded in a complete, unchanged file.
			for _, file := range baseline {
				if len(file.Content) <= budget && !reviewSecret.MatchString(file.Content) {
					input.Skills[name] = append(input.Skills[name], file)
					budget -= len(file.Content)
				}
			}
		}
	}
	return input
}

func (a *Agent) runBackgroundReview(ctx context.Context, sessionID string, turn *reviewCandidate, mode reviewMode, notify func(context.Context, string) error) {
	ctx = scheduler.WithSession(ctx, sessionID)
	start := time.Now()
	outcome := "no_change"
	run := ReviewRun{Trace: &ReviewTrace{UserExcerpt: reviewExcerpt(turn.user, 320)}}
	var runID int64
	if a.sessionStore != nil {
		auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		err := a.sessionStore.db.QueryRowContext(auditCtx, "INSERT INTO agent_review_runs(session_id,created_at,scope) VALUES(?,?,?) RETURNING id", sessionID, start.UTC(), mode).Scan(&runID)
		cancel()
		if err != nil {
			a.logger.Warn("could not record background review start", map[string]any{"session_id": sessionID})
		}
	}
	fields := map[string]any{"session_id": sessionID, "memory_due": mode&memoryReview != 0, "skill_due": mode&skillReview != 0}
	defer func() {
		if ctx.Err() != nil {
			fields["context_status"] = ctx.Err().Error()
			if len(run.Changes) == 0 {
				outcome = "interrupted"
			}
		}
		if runID != 0 {
			finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			changes, _ := json.Marshal(run.Changes)
			if err := a.sessionStore.finishReview(finish, runID, sessionID, start.UTC(), outcome, run, string(changes)); err != nil {
				a.logger.Warn("could not record background review result", map[string]any{"session_id": sessionID})
			}
		}
		fields["outcome"] = outcome
		fields["duration_ms"] = time.Since(start).Milliseconds()
		a.logger.Info("background review finished", fields)
	}()
	tool, _ := a.toolsRegistry.Get("file_ops")
	files, _ := tool.(*tools.FileOpsTool)
	input := a.gatherReviewInput(ctx, turn, mode, files)
	if len(input.Conversation) == 0 || ctx.Err() != nil {
		return
	}
	plan, err := a.reviewFork(ctx, turn, mode, &input, files, &run)
	if err != nil {
		outcome = "review_failed"
		return
	}
	// Retain the structured decision only. Raw model responses and reasoning are never persisted here.
	proposal, _ := json.MarshalIndent(plan, "", "  ")
	if !reviewSecret.Match(proposal) {
		run.Trace.Proposal = string(proposal)
	}
	fields["proposed_facts"] = len(plan.Facts)
	fields["proposed_skill"] = plan.Skill != nil
	saved, pinned, updated := 0, 0, 0
	for _, fact := range plan.Facts {
		evidence := strings.TrimSpace(fact.Evidence)
		if mode&memoryReview == 0 || ctx.Err() != nil {
			break
		}
		if reviewSecret.MatchString(fact.Text) || len([]rune(evidence)) < 8 ||
			!slices.ContainsFunc(input.Conversation, func(line reviewLine) bool {
				return line.Role == llm.RoleUser && strings.Contains(line.Text, evidence)
			}) {
			continue
		}
		switch fact.Action {
		case "", "add":
			if fact.ID != "" || tools.ValidateMemoryFact(fact.Text) != nil {
				continue
			}
			wantPin := fact.Pinned != nil && *fact.Pinned
			item, err := a.memoryManager.ReviewAdd(ctx, fact.Text, wantPin)
			if wantPin && errors.Is(err, tools.ErrPinLimit) {
				item, err = a.memoryManager.ReviewAdd(ctx, fact.Text, false)
			}
			if err == nil && item != nil {
				saved++
				run.Changes = append(run.Changes, ReviewChange{Target: item.ID, After: memoryReviewText(item.Content, item.Pinned)})
				if item.Pinned {
					pinned++
				}
			}
		case "update", "pin", "unpin":
			// The ID must have been read by this fork and the write rechecks that exact version.
			idx := slices.IndexFunc(input.ExistingFacts, func(item tools.MemoryItem) bool { return item.ID == fact.ID })
			if idx == -1 {
				continue
			}
			if fact.Action == "update" {
				if tools.ValidateMemoryFact(fact.Text) != nil {
					continue
				}
			} else {
				wantPin := fact.Action == "pin"
				fact.Pinned, fact.Text = &wantPin, ""
			}
			if changed, err := a.memoryManager.ReviewUpdate(ctx, input.ExistingFacts[idx], fact.Text, fact.Pinned); err == nil && changed {
				updated++
				old := input.ExistingFacts[idx]
				text, pin := fact.Text, old.Pinned
				if text == "" {
					text = old.Content
				}
				if fact.Pinned != nil {
					pin = *fact.Pinned
				}
				run.Changes = append(run.Changes, ReviewChange{Target: old.ID, Before: memoryReviewText(old.Content, old.Pinned), After: memoryReviewText(text, pin)})
			}
		}
	}
	var paths []string
	if skill := plan.Skill; mode&skillReview != 0 && files != nil && skill != nil && ctx.Err() == nil &&
		!slices.ContainsFunc(skill.Edits, func(edit tools.ReviewSkillEdit) bool { return reviewSecret.MatchString(edit.After) }) {
		paths, err = files.ApplyReviewSkill(ctx, skill.Name, input.Skills[skill.Name], skill.Edits)
		for _, edit := range skill.Edits {
			if slices.Contains(paths, edit.Path) {
				run.Changes = append(run.Changes, ReviewChange{Target: skill.Name + "/" + edit.Path, Before: edit.Before, After: edit.After})
			}
		}
		if err != nil && ctx.Err() == nil {
			fields["skill_edit_declined"] = true
		}
	}
	fields["saved_facts"], fields["updated_facts"], fields["pinned_facts"], fields["skill_files_changed"] = saved, updated, pinned, len(paths)
	if saved == 0 && updated == 0 && len(paths) == 0 {
		if len(plan.Facts) > 0 || plan.Skill != nil {
			outcome = "no_edits_applied"
		}
		return
	}
	outcome = "applied"
	proposed := len(plan.Facts)
	if plan.Skill != nil {
		proposed += len(plan.Skill.Edits)
	}
	if len(run.Changes) < proposed {
		outcome = "partially_applied"
	}
	noticeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	fa := a.GetConfig().DefaultLanguage == "fa"
	header := "💾 Self-improvement review"
	var changes []string
	if fa {
		header = "💾 مرور یادگیری خودکار"
	}
	if saved > 0 {
		change := fmt.Sprintf("%d memory entries saved", saved)
		if fa {
			change = fmt.Sprintf("%d فکت در حافظه ذخیره شد", saved)
		}
		changes = append(changes, change)
	}
	if pinned > 0 {
		change := fmt.Sprintf("%d pinned", pinned)
		if fa {
			change = fmt.Sprintf("%d فکت پین شد", pinned)
		}
		changes = append(changes, change)
	}
	if updated > 0 {
		change := fmt.Sprintf("%d memory entries updated", updated)
		if updated == 1 {
			change = "1 memory entry updated"
		}
		if fa {
			change = fmt.Sprintf("%d فکت حافظه به‌روز شد", updated)
		}
		changes = append(changes, change)
	}
	if len(paths) > 0 {
		change := fmt.Sprintf("Skill %q updated (%s)", plan.Skill.Name, strings.Join(paths, ", "))
		if fa {
			change = fmt.Sprintf("اسکیل %q به‌روز شد (%s)", plan.Skill.Name, strings.Join(paths, ", "))
		}
		changes = append(changes, change)
	}
	notice := header + " — " + strings.Join(changes, " · ")
	if err := a.sessionStore.SaveReviewNotice(noticeCtx, sessionID, notice); err != nil {
		a.logger.Warn("could not store background review notice", map[string]any{"session_id": sessionID})
		return
	}
	if notify != nil && ctx.Err() == nil {
		if err := notify(noticeCtx, notice); err != nil {
			a.logger.Warn("could not deliver background review notice", map[string]any{"session_id": sessionID})
		}
	}
}
