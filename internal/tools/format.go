package tools

import (
	"encoding/json"
	"fmt"
	"strings"
)

// FormatToolStatus returns a friendly human-readable description of a tool execution with language support
func FormatToolStatus(toolName, toolArgs string) string {
	return FormatToolStatusWithLang("en", toolName, toolArgs)
}

// FormatToolStatusWithLang returns localized tool execution status for "en" or "fa"
func FormatToolStatusWithLang(lang, toolName, toolArgs string) string {
	isFa := strings.ToLower(lang) == "fa"

	switch toolName {
	case "web_search":
		var args struct {
			Query string `json:"query"`
		}
		_ = json.Unmarshal([]byte(toolArgs), &args)
		if args.Query != "" {
			if isFa {
				return fmt.Sprintf("🔍 در حال جستجو در وب برای: %s...", args.Query)
			}
			return fmt.Sprintf("🔍 Searching the web for: %s...", args.Query)
		}
		if isFa {
			return "🔍 در حال جستجو در وب..."
		}
		return "🔍 Searching the web..."

	case "session_history":
		if isFa {
			return "در حال بررسی گفتگوهای قبلی..."
		}
		return "Looking through past conversations..."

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
			if isFa {
				return fmt.Sprintf("🌐 دریافت محتوای وب: %s", u)
			}
			return fmt.Sprintf("🌐 Fetching web content: %s", u)
		}
		if isFa {
			return "🌐 در حال دریافت و تحلیل محتوای لینک وب..."
		}
		return "🌐 Fetching and analyzing web page..."

	case "run_code", "code_runner":
		var args struct {
			Language string `json:"language"`
		}
		_ = json.Unmarshal([]byte(toolArgs), &args)
		codeLang := strings.ToLower(strings.TrimSpace(args.Language))
		if codeLang == "bash" || codeLang == "sh" {
			if isFa {
				return "💻 در حال اجرای دستور در محیط شل..."
			}
			return "💻 Running shell command..."
		}
		if isFa {
			return "🐍 در حال اجرای اسکریپت پایتون و پردازش داده‌ها..."
		}
		return "🐍 Running Python script..."

	case "save_memory", "memory_manager":
		if isFa {
			return "🧠 در حال ذخیره و به‌روزرسانی حافظه بلندمدت..."
		}
		return "🧠 Updating persistent memory..."

	case "schedule_task":
		if isFa {
			return "⏰ در حال ثبت و زمان‌بندی وظیفه در تقویم..."
		}
		return "⏰ Scheduling task in calendar..."

	case "file_ops":
		var args struct {
			Action string `json:"action"`
			Path   string `json:"path"`
		}
		_ = json.Unmarshal([]byte(toolArgs), &args)
		if args.Action != "" && args.Path != "" {
			if isFa {
				return fmt.Sprintf("📂 عملیات %s بر روی فایل %s...", args.Action, args.Path)
			}
			return fmt.Sprintf("📂 Performing %s on %s...", args.Action, args.Path)
		}
		if isFa {
			return "📂 در حال کار با فایل‌ها در محیط کاری..."
		}
		return "📂 Managing files in workspace..."

	case "send_file":
		var args struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal([]byte(toolArgs), &args)
		if args.Path != "" {
			if isFa {
				return fmt.Sprintf("📁 آماده‌سازی و ارسال فایل %s...", args.Path)
			}
			return fmt.Sprintf("📁 Preparing and delivering file %s...", args.Path)
		}
		if isFa {
			return "📁 در حال آماده‌سازی و ارسال فایل برای دانلود..."
		}
		return "📁 Delivering file for user..."

	case "whiteboard":
		var args struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal([]byte(toolArgs), &args)
		if args.Title != "" {
			if isFa {
				return fmt.Sprintf("🎨 در حال ترسیم وایت‌بورد: %s...", args.Title)
			}
			return fmt.Sprintf("🎨 Drawing whiteboard: %s...", args.Title)
		}
		if isFa {
			return "🎨 در حال طراحی وایت‌بورد تعاملی..."
		}
		return "🎨 Creating interactive whiteboard..."

	case "manage_settings":
		if isFa {
			return "⚙️ در حال بررسی و تغییر تنظیمات سیستم..."
		}
		return "⚙️ Managing system settings..."

	default:
		if isFa {
			return fmt.Sprintf("⚙️ در حال اجرای ابزار %s...", toolName)
		}
		return fmt.Sprintf("⚙️ Executing %s...", toolName)
	}
}
