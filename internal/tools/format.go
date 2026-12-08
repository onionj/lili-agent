package tools

import (
	"encoding/json"
	"fmt"
	"github.com/onionj/lili-agent/internal/locale"
	"strings"
)

// FormatToolStatus returns a friendly human-readable description of a tool execution with language support
func FormatToolStatus(toolName, toolArgs string) string {
	return FormatToolStatusWithLang("en", toolName, toolArgs)
}

// FormatToolStatusWithLang returns localized tool execution status for "en" or "fa"
func FormatToolStatusWithLang(lang, toolName, toolArgs string) string {

	switch toolName {
	case "web_search":
		var args struct {
			Query string `json:"query"`
		}
		_ = json.Unmarshal([]byte(toolArgs), &args)
		if args.Query != "" {
			return fmt.Sprintf(locale.Text(lang, locale.ToolSearchingTheWebForS), args.Query)
		}
		return locale.Text(lang, locale.ToolSearchingTheWeb)

	case "session_history":
		return locale.Text(lang, locale.ToolLookingThroughPastConversations)

	case "fetch_web_page":
		var args struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal([]byte(toolArgs), &args)
		if args.URL != "" {
			u := args.URL
			if len(u) > 50 {
				u = u[:50] + "..."
			}
			return fmt.Sprintf(locale.Text(lang, locale.ToolFetchingWebContentS), u)
		}
		return locale.Text(lang, locale.ToolFetchingAndAnalyzingWebPage)

	case "run_code", "code_runner":
		var args struct {
			Language string `json:"language"`
		}
		_ = json.Unmarshal([]byte(toolArgs), &args)
		codeLang := strings.ToLower(strings.TrimSpace(args.Language))
		if codeLang == "bash" || codeLang == "sh" {
			return locale.Text(lang, locale.ToolRunningShellCommand)
		}
		return locale.Text(lang, locale.ToolRunningPythonScript)

	case "manage_memory", "save_memory", "memory_manager":
		return locale.Text(lang, locale.ToolUpdatingPersistentMemory)

	case "schedule_task":
		return locale.Text(lang, locale.ToolSchedulingTaskInCalendar)

	case "file_ops":
		var args struct {
			Action string `json:"action"`
			Path   string `json:"path"`
		}
		_ = json.Unmarshal([]byte(toolArgs), &args)
		if args.Action != "" && args.Path != "" {
			return fmt.Sprintf(locale.Text(lang, locale.ToolPerformingSOnS), args.Action, args.Path)
		}
		return locale.Text(lang, locale.ToolManagingFilesInWorkspace)

	case "send_file":
		var args struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal([]byte(toolArgs), &args)
		if args.Path != "" {
			return fmt.Sprintf(locale.Text(lang, locale.ToolPreparingAndDeliveringFileS), args.Path)
		}
		return locale.Text(lang, locale.ToolDeliveringFileForUser)

	case "whiteboard":
		var args struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal([]byte(toolArgs), &args)
		if args.Title != "" {
			return fmt.Sprintf(locale.Text(lang, locale.ToolDrawingWhiteboardS), args.Title)
		}
		return locale.Text(lang, locale.ToolCreatingInteractiveWhiteboard)

	case "manage_settings":
		return locale.Text(lang, locale.ToolManagingSystemSettings)

	default:
		return fmt.Sprintf(locale.Text(lang, locale.ToolExecutingS), toolName)
	}
}
