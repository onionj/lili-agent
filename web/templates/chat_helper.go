package templates

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
)

type FileDisplayData struct {
	FilePath      string `json:"file_path"`
	FileName      string `json:"file_name"`
	SizeBytes     int64  `json:"size_bytes"`
	FormattedSize string `json:"formatted_size"`
	Caption       string `json:"caption"`
	IsImage       bool   `json:"is_image"`
}

func ParseSendFileResult(raw string) (*FileDisplayData, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, false
	}
	var res tools.SendFileResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		return nil, false
	}
	if !res.Success || res.FileName == "" {
		return nil, false
	}
	ext := strings.ToLower(filepath.Ext(res.FileName))
	isImg := ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".gif" || ext == ".webp"
	return &FileDisplayData{
		FilePath:      res.FilePath,
		FileName:      res.FileName,
		SizeBytes:     res.SizeBytes,
		FormattedSize: res.FormattedSize,
		Caption:       res.Caption,
		IsImage:       isImg,
	}, true
}

type WhiteboardDisplayData struct {
	ID         string                    `json:"id"`
	Title      string                    `json:"title"`
	Format     string                    `json:"format"`
	SVGContent string                    `json:"svg_content"`
	Slides     []tools.WhiteboardSlide   `json:"slides"`
	Stickers   []tools.WhiteboardSticker `json:"stickers"`
	MediaURL   string                    `json:"media_url"`
	Caption    string                    `json:"caption"`
}

func ParseWhiteboardResult(raw string) (*WhiteboardDisplayData, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, false
	}
	var data WhiteboardDisplayData
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return nil, false
	}
	if data.Title == "" && data.SVGContent == "" && len(data.Slides) == 0 {
		return nil, false
	}
	return &data, true
}

func requiresSafetyApproval(call agent.ToolExecutionRecord) bool {
	if call.Name != "run_code" || call.Result == "" {
		return false
	}
	var result struct {
		Status string `json:"status"`
	}
	return json.Unmarshal([]byte(call.Result), &result) == nil && result.Status == "requires_user_approval"
}

type ChatDisplayItem struct {
	Role        string
	Content     string
	ToolCalls   []agent.ToolExecutionRecord
	Attachments []llm.Attachment
}

func GetToolIcon(toolName string) string {
	switch strings.ToLower(toolName) {
	case "run_code":
		return "🐍"
	case "web_search":
		return "🌐"
	case "fetch_web_page":
		return "📄"
	case "save_memory":
		return "🧠"
	case "schedule_task":
		return "⏰"
	case "file_ops":
		return "📁"
	case "send_file":
		return "📎"
	case "manage_settings":
		return "⚙️"
	default:
		return "🛠️"
	}
}

func GetStickerEmoji(id string) string {
	switch strings.ToLower(id) {
	case "cat-coder":
		return "🐱💻"
	case "cat-happy":
		return "🐱✨"
	case "cat-detective":
		return "🐱🔍"
	case "cat-coffee":
		return "🐱☕"
	case "cat-celebrate":
		return "🐱🎉"
	case "cat-rocket":
		return "🐱🚀"
	case "cat-shield":
		return "🐱🛡️"
	case "sticky-yellow", "sticky-note":
		return "📝"
	case "sticky-pink":
		return "💖"
	case "sticky-blue":
		return "💎"
	case "marker-check":
		return "✅"
	case "marker-arrow":
		return "➡️"
	case "marker-circle":
		return "⭕"
	default:
		return "✨"
	}
}

func FormatJSON(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var obj any
	if err := json.Unmarshal([]byte(raw), &obj); err == nil {
		if b, err := json.MarshalIndent(obj, "", "  "); err == nil {
			return string(b)
		}
	}
	return raw
}

// BuildChatDisplayItems stitches raw LLM history messages (user, assistant, tool) into cohesive UI items
func BuildChatDisplayItems(history []llm.Message) []ChatDisplayItem {
	var items []ChatDisplayItem
	var pendingTools []agent.ToolExecutionRecord
	var pendingText []string
	toolIndexMap := make(map[string]int)

	for _, msg := range history {
		if msg.Role == "user" {
			if len(pendingTools) > 0 {
				items = append(items, ChatDisplayItem{
					Role:      "assistant",
					Content:   strings.Join(pendingText, "\n\n"),
					ToolCalls: pendingTools,
				})
				pendingTools = nil
				pendingText = nil
				toolIndexMap = make(map[string]int)
			}
			items = append(items, ChatDisplayItem{
				Role:        "user",
				Content:     msg.Content,
				Attachments: msg.Attachments,
			})
		} else if msg.Role == "assistant" {
			if len(msg.ToolCalls) > 0 {
				for _, tc := range msg.ToolCalls {
					rec := agent.ToolExecutionRecord{
						ID:        tc.ID,
						Name:      tc.Function.Name,
						Arguments: tc.Function.Arguments,
					}
					toolIndexMap[tc.ID] = len(pendingTools)
					pendingTools = append(pendingTools, rec)
				}
				if msg.Content != "" {
					pendingText = append(pendingText, msg.Content)
				}
			} else if msg.Content != "" {
				items = append(items, ChatDisplayItem{
					Role:      "assistant",
					Content:   msg.Content,
					ToolCalls: pendingTools,
				})
				pendingTools = nil
				pendingText = nil
				toolIndexMap = make(map[string]int)
			}
		} else if msg.Role == agent.RoleCompactionNotice || msg.Role == agent.RoleReviewNotice {
			items = append(items, ChatDisplayItem{Role: msg.Role, Content: msg.Content})
		} else if msg.Role == "tool" {
			if idx, ok := toolIndexMap[msg.ToolCallID]; ok && idx < len(pendingTools) {
				pendingTools[idx].Result = msg.Content
			}
		}
	}

	if len(pendingTools) > 0 {
		items = append(items, ChatDisplayItem{
			Role:      "assistant",
			Content:   strings.Join(pendingText, "\n\n"),
			ToolCalls: pendingTools,
		})
	}

	return items
}
