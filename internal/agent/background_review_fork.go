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

var errReviewFinalToolCall = errors.New("background review requested a tool instead of a final proposal")

var errReviewNoChoice = errors.New("empty_model_response")
var errReviewInvalidProposal = errors.New("invalid_proposal")
var errReviewInvalidTools = errors.New("invalid_tool_calls")

func reviewVisibleFacts(facts []tools.MemoryItem) []tools.MemoryItem {
	return slices.DeleteFunc(facts, func(item tools.MemoryItem) bool {
		return reviewSecret.MatchString(item.Content)
	})
}

func reviewRequest(turn *reviewCandidate, mode reviewMode, input reviewInput) (llm.ChatRequest, bool, error) {
	req := turn.request
	sections := []string{strings.TrimSpace(prompts.BackgroundReview)}
	if mode&memoryReview != 0 {
		sections = append(sections, strings.TrimSpace(prompts.BackgroundMemory))
	}
	if mode&skillReview != 0 {
		sections = append(sections, strings.TrimSpace(prompts.BackgroundSkills))
	}
	instructions := strings.Join(sections, "\n\n")
	data, err := json.Marshal(input)
	if err != nil {
		return req, false, err
	}
	req.Messages = append(slices.Clone(req.Messages), turn.final, llm.Message{Role: llm.RoleUser, Content: instructions + "\n" + string(data)})
	return req, true, nil
}

func (a *Agent) reviewFork(ctx context.Context, turn *reviewCandidate, mode reviewMode, input *reviewInput, files *tools.FileOpsTool, run *ReviewRun) (reviewPlan, error) {
	req, reused, err := reviewRequest(turn, mode, *input)
	if err != nil {
		return reviewPlan{}, err
	}
	if run.Trace != nil {
		run.Trace.ReusedPrefix = reused
	}
	client := turn.client
	limit := a.GetConfig().MaxIterations
	// Reviews keep a bounded tool budget even when chat is unlimited or has a higher cap.
	const maxReviewIterations = 100
	if limit == UnlimitedIterations || limit > maxReviewIterations {
		limit = maxReviewIterations
	}
	timeout := scheduler.RunContextFrom(ctx).ModelRequestTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	for step := 0; step < limit; step++ {
		if err := ctx.Err(); err != nil {
			return reviewPlan{}, err
		}
		finalStep := step+1 == limit
		if finalStep {
			req.ToolChoice = "none"
		}
		start := time.Now()
		run.Calls++
		var usage *ReviewRequestUsage
		if run.Trace != nil {
			run.Trace.Requests = append(run.Trace.Requests, ReviewRequestUsage{})
			usage = &run.Trace.Requests[len(run.Trace.Requests)-1]
		}
		var resp *llm.ChatResponse
		requestCtx, cancelRequest := llm.WithRequestTimeout(ctx, timeout)
		if turn.stream {
			resp, err = client.ChatStream(requestCtx, req, nil)
		} else {
			resp, err = client.Chat(requestCtx, req)
		}
		requestErr := requestCtx.Err()
		cancelRequest()
		if requestErr != nil {
			return reviewPlan{}, requestErr
		}
		if err != nil {
			return reviewPlan{}, err
		}
		if usage != nil && resp != nil {
			usage.Input, usage.Output = resp.Usage.PromptTokens, resp.Usage.CompletionTokens
			if details := resp.Usage.PromptTokensDetails; details != nil {
				usage.Cached = &details.CachedTokens
			}
		}
		if resp == nil {
			return reviewPlan{}, errReviewNoChoice
		}
		run.Tokens += max(resp.Usage.TotalTokens, resp.Usage.PromptTokens+resp.Usage.CompletionTokens)

		if a.tokenTracker != nil {
			_ = a.tokenTracker.RecordLog(ctx, scheduler.SessionFromContext(ctx), resp.Model, "[Self-improvement review]", resp.Usage, time.Since(start).Milliseconds(), step+1)
		}
		if err := ctx.Err(); err != nil {
			return reviewPlan{}, err
		}
		if len(resp.Choices) == 0 {
			return reviewPlan{}, errReviewNoChoice
		}
		answer := resp.Choices[0].Message
		if len(answer.ToolCalls) == 0 {
			plan, err := decodeReviewPlan(answer.Content)
			if err != nil {
				return reviewPlan{}, errReviewInvalidProposal
			}
			return plan, nil
		}
		if finalStep {
			return reviewPlan{}, errReviewFinalToolCall
		}
		if len(answer.ToolCalls) > 4 {
			return reviewPlan{}, errReviewInvalidTools
		}
		req.Messages = append(req.Messages, answer)
		for _, call := range answer.ToolCalls {
			if call.ID == "" {
				return reviewPlan{}, errReviewInvalidTools
			}
			result := a.reviewRead(ctx, mode, input, files, call.Function)
			if run.Trace != nil {
				var args struct{ Action string }
				_ = json.Unmarshal([]byte(call.Function.Arguments), &args)
				name := call.Function.Name
				if name != "save_memory" && name != "manage_memory" && name != "file_ops" {
					name = "unsupported tool"
				}
				if slices.Contains([]string{"list", "read", "search", "get", "search_skills"}, args.Action) {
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
	return reviewPlan{}, errReviewFinalToolCall
}

func (a *Agent) reviewRead(ctx context.Context, mode reviewMode, input *reviewInput, files *tools.FileOpsTool, call llm.ToolCallFunction) any {
	const denied = "Only scoped memory and skill reads are available during background review."
	var args struct {
		Action, ID, Path, Query string
		Limit                   int
	}
	if len(call.Arguments) > 2048 || json.Unmarshal([]byte(call.Arguments), &args) != nil {
		return map[string]string{"error": denied}
	}
	if mode&memoryReview != 0 && (call.Name == "manage_memory" || call.Name == "save_memory") {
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
		if args.Action == "search_skills" && args.Path == "" {
			matches, err := files.SearchSkills(ctx, args.Query, args.Limit)
			if err != nil {
				return map[string]string{"error": "Could not search skills."}
			}
			matches = slices.DeleteFunc(matches, func(skill tools.SkillMatch) bool {
				return reviewSecret.MatchString(skill.Description)
			})
			return map[string]any{"skills": matches}
		}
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
