package templates

import (
	"fmt"
	"html"
	"regexp"
	"strings"

	"github.com/a-h/templ"
)

var (
	reCodeBlock  = regexp.MustCompile("(?s)```([a-zA-Z0-9_-]*)\n?(.*?)```")
	reInlineCode = regexp.MustCompile("`([^`\n]+)`")
	reBold       = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	reItalic     = regexp.MustCompile(`\*([^*\n]+)\*`)
	reRawSVGTag  = regexp.MustCompile(`(?s)&lt;svg[\s\S]*?&lt;/svg&gt;`)
)

// RenderMarkdown parses Markdown text into sanitized, safe HTML without risk of XSS
func RenderMarkdown(raw string) templ.Component {
	if strings.TrimSpace(raw) == "" {
		return templ.Raw("")
	}

	// 1. Fully escape raw string to neutralize ANY XSS attack vectors
	escaped := html.EscapeString(raw)

	// Keep block markup outside line parsing and inline formatting.
	var blocks []string
	storeBlock := func(block string) string {
		index := len(blocks)
		blocks = append(blocks, block)
		return fmt.Sprintf("___LILI_MD_BLOCK_%d___", index)
	}
	escaped = reCodeBlock.ReplaceAllStringFunc(escaped, func(match string) string {
		sub := reCodeBlock.FindStringSubmatch(match)
		code := ""
		lang := ""
		if len(sub) > 2 {
			lang = strings.TrimSpace(sub[1])
			code = sub[2]
		}
		langBadge := ""
		if lang != "" {
			langBadge = fmt.Sprintf(`<div style="display: flex; justify-content: space-between; font-size: 0.7rem; color: var(--text-muted); padding: 0.2rem 0.6rem; border-bottom: 1px solid var(--border); background: var(--bg-tertiary);"><span>%s</span></div>`, lang)
		}
		blockHTML := fmt.Sprintf(`<div class="code-block-wrapper" dir="ltr" style="margin: 0.5rem 0; border: 1px solid var(--border); border-radius: 6px; overflow: hidden; background: var(--bg-secondary); direction: ltr !important; text-align: left !important;">%s<pre class="tool-code-pre" dir="ltr" style="margin: 0; padding: 0.75rem; overflow-x: auto; direction: ltr !important; text-align: left !important;"><code>%s</code></pre></div>`, langBadge, code)
		return storeBlock(blockHTML)
	})

	escaped = reRawSVGTag.ReplaceAllStringFunc(escaped, func(m string) string {
		return storeBlock(fmt.Sprintf(`<details class="svg-raw-collapse" style="margin: 0.5rem 0; border: 1px dashed var(--border); border-radius: 6px; padding: 0.4rem 0.75rem; background: var(--bg-tertiary);"><summary style="cursor: pointer; font-size: 0.8rem; font-weight: 600; color: var(--primary);">🎨 مشاهده کد خام وکتور SVG</summary><pre dir="ltr" style="text-align: left; max-height: 180px; overflow-y: auto; font-size: 0.72rem; margin-top: 0.4rem; background: var(--bg-secondary); padding: 0.4rem; border-radius: 4px;"><code>%s</code></pre></details>`, m))
	})

	// Line-by-line processing for headers, lists, and quotes
	lines := strings.Split(escaped, "\n")
	var outLines []string
	inList := false
	listType := "" // "ul" or "ol"

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)

		// Check for unclosed list
		isBullet := strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || strings.HasPrefix(trimmed, "• ")
		isNumbered := len(trimmed) > 2 && trimmed[0] >= '0' && trimmed[0] <= '9' && (trimmed[1] == '.' || (len(trimmed) > 3 && trimmed[2] == '.'))

		if isBullet {
			itemContent := strings.TrimSpace(trimmed[2:])
			if !inList || listType != "ul" {
				if inList {
					outLines = append(outLines, "</"+listType+">")
				}
				outLines = append(outLines, `<ul style="margin: 0.4rem 0; padding-right: 1.4rem; padding-left: 1.4rem; display: flex; flex-direction: column; gap: 0.25rem;">`)
				inList = true
				listType = "ul"
			}
			outLines = append(outLines, fmt.Sprintf(`<li dir="auto">%s</li>`, itemContent))
			continue
		} else if isNumbered {
			dotIdx := strings.Index(trimmed, ".")
			itemContent := strings.TrimSpace(trimmed[dotIdx+1:])
			if !inList || listType != "ol" {
				if inList {
					outLines = append(outLines, "</"+listType+">")
				}
				outLines = append(outLines, `<ol style="margin: 0.4rem 0; padding-right: 1.4rem; padding-left: 1.4rem; display: flex; flex-direction: column; gap: 0.25rem;">`)
				inList = true
				listType = "ol"
			}
			outLines = append(outLines, fmt.Sprintf(`<li dir="auto">%s</li>`, itemContent))
			continue
		} else if inList {
			outLines = append(outLines, "</"+listType+">")
			inList = false
			listType = ""
		}

		if strings.HasPrefix(trimmed, "### ") {
			outLines = append(outLines, fmt.Sprintf(`<h4 dir="auto" style="margin: 0.75rem 0 0.35rem 0; font-size: 0.98rem; font-weight: 700; color: var(--text-primary);">%s</h4>`, trimmed[4:]))
		} else if strings.HasPrefix(trimmed, "## ") {
			outLines = append(outLines, fmt.Sprintf(`<h3 dir="auto" style="margin: 0.9rem 0 0.4rem 0; font-size: 1.1rem; font-weight: 700; color: var(--text-primary);">%s</h3>`, trimmed[3:]))
		} else if strings.HasPrefix(trimmed, "# ") {
			outLines = append(outLines, fmt.Sprintf(`<h3 dir="auto" style="margin: 1rem 0 0.5rem 0; font-size: 1.15rem; font-weight: 800; color: var(--text-primary);">%s</h3>`, trimmed[2:]))
		} else if strings.HasPrefix(trimmed, "&gt; ") {
			outLines = append(outLines, fmt.Sprintf(`<blockquote dir="auto" style="margin: 0.5rem 0; padding: 0.4rem 0.8rem; border-right: 3px solid var(--primary); border-left: 3px solid var(--primary); background: var(--bg-tertiary); border-radius: 4px; color: var(--text-secondary);">%s</blockquote>`, trimmed[5:]))
		} else if trimmed == "" {
			outLines = append(outLines, "<br/>")
		} else if strings.HasPrefix(trimmed, "___LILI_MD_BLOCK_") && strings.HasSuffix(trimmed, "___") {
			outLines = append(outLines, line)
		} else {
			outLines = append(outLines, fmt.Sprintf(`<div class="markdown-line" dir="auto">%s</div>`, line))
		}
	}
	if inList {
		outLines = append(outLines, "</"+listType+">")
	}

	joined := strings.Join(outLines, "\n")

	// Apply inline rules: bold, italic, inline code
	joined = reInlineCode.ReplaceAllString(joined, `<code dir="ltr" style="padding: 0.15rem 0.4rem; font-size: 0.82rem; background: var(--bg-tertiary); border-radius: 4px; font-family: monospace; border: 1px solid var(--border); color: var(--primary); direction: ltr; display: inline-block;">$1</code>`)
	joined = reBold.ReplaceAllString(joined, `<strong style="font-weight: 700; color: var(--text-primary);">$1</strong>`)
	joined = reItalic.ReplaceAllString(joined, `<em>$1</em>`)

	// Restore the extracted blocks.
	for i, cb := range blocks {
		placeholder := fmt.Sprintf("___LILI_MD_BLOCK_%d___", i)
		joined = strings.Replace(joined, placeholder, cb, 1)
	}

	return templ.Raw(joined)
}
