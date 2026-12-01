package agent

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/prompts"
)

const (
	reviewInputBudget = 48000
	reviewOutputLimit = 2000
	reviewCallLimit   = 3
)

func reviewVisibleFacts(facts []tools.MemoryItem) []tools.MemoryItem {
	return slices.DeleteFunc(facts, func(item tools.MemoryItem) bool {
		return reviewSecret.MatchString(item.Content)
	})
}

func reviewRequest(turn *reviewCandidate, mode reviewMode, input reviewInput) (llm.ChatRequest, bool, error) {
	req := turn.request
	// These settings can be read by the router independently of prompt tokenization.
	if req.MaxTokens == nil || *req.MaxTokens > reviewOutputLimit {
		req.MaxTokens = new(reviewOutputLimit)
	}
	sections := []string{strings.TrimSpace(prompts.BackgroundReview)}
	if mode&memoryReview != 0 {
		sections = append(sections, strings.TrimSpace(prompts.BackgroundMemory))
	}
	if mode&skillReview != 0 {
		sections = append(sections, strings.TrimSpace(prompts.BackgroundSkills))
	}
	instructions := strings.Join(sections, "\n\n")
	warm := len(req.Messages) != 0 && reviewSafePrefix(req.Messages) &&
		reviewSafePrefix([]llm.Message{turn.final})
	if warm {
		// Reuse the actual earlier request, including original tool definitions and
		// message boundaries. The answer and the review instruction extend that prefix.
		suffix := input
		suffix.Conversation, suffix.ToolEvidence = nil, nil
		data, err := json.Marshal(suffix)
		if err != nil {
			return req, false, err
		}
		req.Messages = append(slices.Clone(req.Messages), turn.final, llm.Message{
			Role: llm.RoleUser, Content: instructions + "\n" + string(data),
		})
		size, err := reviewRequestCost(req)
		if err != nil || size <= reviewInputBudget {
			return req, true, err
		}
	}
	data, err := json.Marshal(input)
	req.Messages = []llm.Message{{Role: llm.RoleSystem, Content: instructions}, {Role: llm.RoleUser, Content: string(data)}}
	return req, false, err
}

func reviewSafePrefix(messages []llm.Message) bool {
	size := 0
	for _, message := range messages {
		size += len(message.Content)
		if size > 3*reviewInputBudget || len(message.ImageURLs) > 0 || reviewSecret.MatchString(message.Content) {
			return false
		}
		for _, call := range message.ToolCalls {
			size += len(call.Function.Arguments)
			if size > 3*reviewInputBudget || reviewSecret.MatchString(call.Function.Arguments) {
				return false
			}
		}
	}
	return true
}

func reviewRequestCost(req llm.ChatRequest) (int, error) {
	data, err := json.Marshal(req)
	return (len(data) + 2) / 3, err
}

func (a *Agent) reviewFork(ctx context.Context, turn *reviewCandidate, mode reviewMode, input *reviewInput, files *tools.FileOpsTool, run *ReviewRun) (reviewPlan, error) {
	req, _, err := reviewRequest(turn, mode, *input)
	if err != nil {
		return reviewPlan{}, err
	}
	client := turn.client
	remaining := reviewInputBudget
	for step := 0; step < reviewCallLimit; step++ {
		if err := ctx.Err(); err != nil {
			return reviewPlan{}, err
		}
		cost, err := reviewRequestCost(req)
		if err != nil || cost > remaining {
			break
		}
		start := time.Now()
		run.Calls++
		var resp *llm.ChatResponse
		if turn.stream {
			resp, err = client.ChatStream(ctx, req, nil)
		} else {
			resp, err = client.Chat(ctx, req)
		}
		if err != nil {
			return reviewPlan{}, err
		}
		if resp == nil || len(resp.Choices) == 0 {
			break
		}
		run.Tokens += max(resp.Usage.TotalTokens, resp.Usage.PromptTokens+resp.Usage.CompletionTokens)
		remaining -= max(cost, resp.Usage.PromptTokens)
		if a.tokenTracker != nil {
			_ = a.tokenTracker.RecordLog(ctx, scheduler.SessionFromContext(ctx), resp.Model, "[Self-improvement review]", resp.Usage, time.Since(start).Milliseconds(), step+1)
		}
		if err := ctx.Err(); err != nil {
			return reviewPlan{}, err
		}
		answer := resp.Choices[0].Message
		if len(answer.ToolCalls) == 0 {
			return decodeReviewPlan(answer.Content)
		}
		if len(answer.ToolCalls) > 4 || step+1 == reviewCallLimit {
			break
		}
		req.Messages = append(req.Messages, answer)
		for _, call := range answer.ToolCalls {
			if call.ID == "" {
				return reviewPlan{}, errors.New("review tool call has no ID")
			}
			result := a.reviewRead(ctx, mode, input, files, call.Function)
			if run.Trace != nil {
				var args struct{ Action string }
				_ = json.Unmarshal([]byte(call.Function.Arguments), &args)
				name := call.Function.Name
				if name != "save_memory" && name != "file_ops" {
					name = "unsupported tool"
				}
				if slices.Contains([]string{"list", "read", "search", "get"}, args.Action) {
					name += " · " + args.Action
				}
				if _, failed := result.(map[string]string); failed {
					name += " (error)"
				}
				run.Trace.Tools = append(run.Trace.Tools, name)
			}
			data, err := json.Marshal(result)
			if err != nil {
				return reviewPlan{}, err
			}
			req.Messages = append(req.Messages, llm.Message{
				Role: llm.RoleTool, Name: call.Function.Name, ToolCallID: call.ID, Content: string(data),
			})
		}
	}
	return reviewPlan{}, errors.New("background review exceeded its request budget")
}

func (a *Agent) reviewRead(ctx context.Context, mode reviewMode, input *reviewInput, files *tools.FileOpsTool, call llm.ToolCallFunction) any {
	const denied = "Only scoped memory and skill reads are available during background review."
	var args struct {
		Action, ID, Path, Query string
	}
	if len(call.Arguments) > 2048 || json.Unmarshal([]byte(call.Arguments), &args) != nil {
		return map[string]string{"error": denied}
	}
	if mode&memoryReview != 0 && call.Name == "save_memory" {
		var facts []tools.MemoryItem
		var err error
		switch args.Action {
		case "list":
			facts, err = a.memoryManager.ListItems(ctx, 20)
		case "search":
			facts, err = a.memoryManager.SearchItems(ctx, args.Query)
		case "get":
			var fact tools.MemoryItem
			fact, err = a.memoryManager.Item(ctx, args.ID)
			facts = []tools.MemoryItem{fact}
		default:
			return map[string]string{"error": denied}
		}
		if err != nil {
			return map[string]string{"error": "Could not read memory."}
		}
		facts = reviewVisibleFacts(facts)
		for _, fact := range facts {
			if !slices.ContainsFunc(input.ExistingFacts, func(seen tools.MemoryItem) bool { return seen.ID == fact.ID }) {
				input.ExistingFacts = append(input.ExistingFacts, fact)
			}
		}
		return facts
	}
	if mode&skillReview != 0 && files != nil && call.Name == "file_ops" {
		if args.Action == "list" && (args.Path == "skills" || args.Path == "skills/") {
			return files.SkillPaths()
		}
		if suffix, ok := strings.CutPrefix(args.Path, "skills/"); ok && args.Action == "read" {
			skill, path, ok := strings.Cut(suffix, "/")
			if ok {
				baseline, err := files.ReviewSkill(skill)
				if err == nil {
					for _, file := range baseline {
						if file.Path == path && !reviewSecret.MatchString(file.Content) {
							if !slices.ContainsFunc(input.Skills[skill], func(seen tools.ReviewSkillFile) bool { return seen.Path == file.Path }) {
								input.Skills[skill] = append(input.Skills[skill], file)
							}
							return file
						}
					}
				}
			}
		}
	}
	return map[string]string{"error": denied}
}
