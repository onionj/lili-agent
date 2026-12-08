package templates

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"io"
	"regexp"
	"strings"

	"github.com/a-h/templ"
	"github.com/onionj/lili-agent/internal/locale"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"
)

var (
	reCodeBlock    = regexp.MustCompile("(?s)```([a-zA-Z0-9_-]*)\n?(.*?)```")
	reOrdered      = regexp.MustCompile(`^[0-9]+\. `)
	reTableDivider = regexp.MustCompile(`^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$`)
	markdownParser = goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough))
	reRawSVGTag    = regexp.MustCompile(`(?s)&lt;svg[\s\S]*?&lt;/svg&gt;`)
)

// RenderMarkdown parses Markdown text into sanitized, safe HTML without risk of XSS
func RenderMarkdown(raw string) templ.Component {
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		return renderMarkdown(raw, T(ctx, locale.SVGSourceLabel)).Render(ctx, w)
	})
}
func renderMarkdown(raw, svgLabel string) templ.Component {
	if strings.TrimSpace(raw) == "" {
		return templ.Raw("")
	}

	// 1. Fully escape raw string to neutralize ANY XSS attack vectors
	escaped := html.EscapeString(raw)

	// Keep block markup outside line parsing and inline formatting.
	var blocks []string
	blockPrefix := "___LILI_MD_BLOCK_"
	for strings.Contains(escaped, blockPrefix) {
		blockPrefix = "_" + blockPrefix
	}
	storeBlock := func(block string) string {
		index := len(blocks)
		blocks = append(blocks, block)
		return fmt.Sprintf("%s%d___", blockPrefix, index)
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
		return storeBlock(fmt.Sprintf(`<details class="svg-raw-collapse" style="margin: 0.5rem 0; border: 1px dashed var(--border); border-radius: 6px; padding: 0.4rem 0.75rem; background: var(--bg-tertiary);"><summary style="cursor: pointer; font-size: 0.8rem; font-weight: 600; color: var(--primary);">%s</summary><pre dir="ltr" style="text-align: left; max-height: 180px; overflow-y: auto; font-size: 0.72rem; margin-top: 0.4rem; background: var(--bg-secondary); padding: 0.4rem; border-radius: 4px;"><code>%s</code></pre></details>`, html.EscapeString(svgLabel), m))
	})

	// Line-by-line processing for headers, lists, and quotes
	lines := strings.Split(escaped, "\n")
	var outLines []string
	inList := false
	listType := "" // "ul" or "ol"

	for index := 0; index < len(lines); index++ {
		line := lines[index]
		trimmed := strings.TrimSpace(line)

		marker, item, _ := strings.Cut(trimmed, " ")
		isBullet := item != "" && (marker == "-" || marker == "*" || marker == "•")
		orderedMarker := reOrdered.FindString(trimmed)

		if isBullet {
			itemContent := strings.TrimSpace(item)
			if !inList || listType != "ul" {
				if inList {
					outLines = append(outLines, "</"+listType+">")
				}
				outLines = append(outLines, `<ul style="margin: 0.4rem 0; padding-right: 1.4rem; padding-left: 1.4rem; display: flex; flex-direction: column; gap: 0.25rem;">`)
				inList = true
				listType = "ul"
			}
			outLines = append(outLines, fmt.Sprintf(`<li dir="auto">%s</li>`, inlineMarkdown(itemContent)))
			continue
		} else if orderedMarker != "" {
			itemContent := strings.TrimSpace(strings.TrimPrefix(trimmed, orderedMarker))
			if !inList || listType != "ol" {
				if inList {
					outLines = append(outLines, "</"+listType+">")
				}
				outLines = append(outLines, `<ol style="margin: 0.4rem 0; padding-right: 1.4rem; padding-left: 1.4rem; display: flex; flex-direction: column; gap: 0.25rem;">`)
				inList = true
				listType = "ol"
			}
			outLines = append(outLines, fmt.Sprintf(`<li dir="auto">%s</li>`, inlineMarkdown(itemContent)))
			continue
		} else if inList {
			outLines = append(outLines, "</"+listType+">")
			inList = false
			listType = ""
		}

		if strings.Contains(trimmed, "|") && index+1 < len(lines) && reTableDivider.MatchString(lines[index+1]) {
			end := index + 2
			for end < len(lines) && strings.Contains(lines[end], "|") {
				end++
			}
			var table bytes.Buffer
			if renderChatMarkdown([]byte(strings.Join(lines[index:end], "\n")), &table) == nil && strings.HasPrefix(table.String(), "<table>") {
				outLines = append(outLines, storeBlock(`<div class="markdown-table-scroll" dir="auto">`+table.String()+`</div>`))
				index = end - 1
				continue
			}
		}

		if strings.HasPrefix(trimmed, "### ") {
			outLines = append(outLines, fmt.Sprintf(`<h4 dir="auto" style="margin: 0.75rem 0 0.35rem 0; font-size: 0.98rem; font-weight: 700; color: var(--text-primary);">%s</h4>`, inlineMarkdown(trimmed[4:])))
		} else if strings.HasPrefix(trimmed, "## ") {
			outLines = append(outLines, fmt.Sprintf(`<h3 dir="auto" style="margin: 0.9rem 0 0.4rem 0; font-size: 1.1rem; font-weight: 700; color: var(--text-primary);">%s</h3>`, inlineMarkdown(trimmed[3:])))
		} else if strings.HasPrefix(trimmed, "# ") {
			outLines = append(outLines, fmt.Sprintf(`<h3 dir="auto" style="margin: 1rem 0 0.5rem 0; font-size: 1.15rem; font-weight: 800; color: var(--text-primary);">%s</h3>`, inlineMarkdown(trimmed[2:])))
		} else if strings.HasPrefix(trimmed, "&gt; ") {
			outLines = append(outLines, fmt.Sprintf(`<blockquote dir="auto" style="margin: 0.5rem 0; padding: 0.4rem 0.8rem; border-right: 3px solid var(--primary); border-left: 3px solid var(--primary); background: var(--bg-tertiary); border-radius: 4px; color: var(--text-secondary);">%s</blockquote>`, inlineMarkdown(trimmed[5:])))
		} else if trimmed == "" {
			outLines = append(outLines, "<br/>")
		} else if strings.HasPrefix(trimmed, blockPrefix) && strings.HasSuffix(trimmed, "___") {
			outLines = append(outLines, line)
		} else {
			outLines = append(outLines, fmt.Sprintf(`<div class="markdown-line" dir="auto">%s</div>`, inlineMarkdown(line)))
		}
	}
	if inList {
		outLines = append(outLines, "</"+listType+">")
	}

	joined := strings.Join(outLines, "\n")

	// Restore the extracted blocks.
	for i, cb := range blocks {
		placeholder := fmt.Sprintf("%s%d___", blockPrefix, i)
		joined = strings.Replace(joined, placeholder, cb, 1)
	}

	return templ.Raw(joined)
}

// The prefix keeps inline-only input in a paragraph even when it starts with a block marker.
func inlineMarkdown(escaped string) string {
	const prefix = "lili-inline: "
	var out bytes.Buffer
	if err := renderChatMarkdown([]byte(prefix+escaped), &out); err != nil {
		return escaped
	}
	rendered, ok := strings.CutPrefix(out.String(), "<p>"+prefix)
	if !ok {
		return escaped
	}
	rendered = strings.TrimSuffix(rendered, "</p>\n")
	return strings.ReplaceAll(rendered, "<code>", `<code dir="ltr">`)
}

func renderChatMarkdown(source []byte, out io.Writer) error {
	doc := markdownParser.Parser().Parse(text.NewReader(source))
	// Chat transcripts render image labels locally instead of automatically contacting remote image hosts.
	var images []ast.Node
	if err := ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if _, ok := node.(*ast.Image); entering && ok {
			images = append(images, node)
		}
		return ast.WalkContinue, nil
	}); err != nil {
		return err
	}
	for _, image := range images {
		if parent := image.Parent(); parent != nil {
			parent.ReplaceChild(parent, image, ast.NewString(image.Text(source)))
		}
	}
	return markdownParser.Renderer().Render(out, source, doc)
}
