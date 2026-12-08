package telegram

import (
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	tableast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

var telegramMarkdown = goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough))

// Keep the Telegram tags used by existing replies, including the SVG source
// disclosure. Other raw HTML is displayed as escaped text.
var telegramRawTag = regexp.MustCompile(`(?i)</?(?:b|strong|i|em|u|ins|s|strike|del|code|pre|blockquote)>|<blockquote[ \t]+expandable>|<code[ \t]+class="language-[a-z0-9_+-]+">`)

type telegramMessage struct {
	html  string
	plain string
}

func formatTelegramMessages(raw string) []telegramMessage {
	source := []byte(raw)
	document := telegramMarkdown.Parser().Parse(text.NewReader(source))
	renderer := telegramRenderer{source: source}
	renderer.children(document)
	renderer.flush()
	messages := renderer.messages
	if len(messages) == 0 && strings.TrimSpace(raw) != "" {
		renderer.writeText(raw)
		renderer.flush()
		messages = renderer.messages
	}
	if len(messages) == 1 && len(raw) <= maxTelegramChunk {
		messages[0].plain = raw
	}
	return messages
}

type telegramRenderer struct {
	source     []byte
	messages   []telegramMessage
	html       strings.Builder
	plain      strings.Builder
	tags       []telegramTag
	openBytes  int
	closeBytes int
}

type telegramTag struct {
	name  string
	open  string
	close string
}

func (r *telegramRenderer) children(node ast.Node) {
	for child := node.FirstChild(); child != nil; child = child.NextSibling() {
		if child.PreviousSibling() != nil && child.Type() == ast.TypeBlock {
			r.writeText("\n")
			if child.HasBlankPreviousLines() {
				r.writeText("\n")
			}
		}
		r.node(child)
	}
}

func (r *telegramRenderer) node(node ast.Node) {
	switch n := node.(type) {
	case *ast.Text:
		value := n.Value(r.source)
		if !n.IsRaw() {
			value = decodeMarkdownText(value)
		}
		r.writeText(string(value))
		if n.HardLineBreak() || n.SoftLineBreak() {
			r.writeText("\n")
		}
	case *ast.String:
		value := n.Value
		if !n.IsRaw() && !n.IsCode() {
			value = decodeMarkdownText(value)
		}
		r.writeText(string(value))
	case *ast.Heading:
		r.wrap(n, "b")
	case *ast.Emphasis:
		if n.Level == 2 {
			r.wrap(n, "b")
		} else {
			r.wrap(n, "i")
		}
	case *tableast.Strikethrough:
		r.wrap(n, "s")
	case *ast.Blockquote:
		r.wrap(n, "blockquote")
	case *ast.ThematicBreak:
		r.writeText("---")
	case *ast.List:
		number := n.Start
		for item := n.FirstChild(); item != nil; item = item.NextSibling() {
			if item.PreviousSibling() != nil {
				r.writeText("\n")
			}
			if n.IsOrdered() {
				r.writeText(strconv.Itoa(number) + string(n.Marker) + " ")
				number++
			} else {
				r.writeText(string(n.Marker) + " ")
			}
			r.children(item)
		}
	case *ast.Link:
		r.link(n.Destination, func() { r.children(n) })
	case *ast.Image:
		r.link(n.Destination, func() { r.children(n) })
	case *ast.AutoLink:
		target := n.URL(r.source)
		if n.AutoLinkType == ast.AutoLinkEmail {
			target = []byte("mailto:" + string(target))
		}
		r.link(target, func() { r.writeText(string(n.Label(r.source))) })
	case *ast.CodeSpan:
		r.open("code", "<code>")
		for child := n.FirstChild(); child != nil; child = child.NextSibling() {
			line := string(child.(*ast.Text).Value(r.source))
			if strings.HasSuffix(line, "\n") {
				line = strings.TrimSuffix(line, "\n") + " "
			}
			r.writeText(line)
		}
		r.close("code")
	case *ast.CodeBlock, *ast.FencedCodeBlock:
		r.open("pre", "<pre>")
		r.open("code", "<code>")
		r.writeText(string(n.Lines().Value(r.source)))
		r.close("code")
		r.close("pre")
	case *ast.RawHTML:
		r.rawHTML(string(n.Segments.Value(r.source)))
	case *ast.HTMLBlock:
		value := n.Lines().Value(r.source)
		if n.HasClosure() {
			value = append(value, n.ClosureLine.Value(r.source)...)
		}
		r.rawHTML(strings.TrimSuffix(string(value), "\n"))
	case *tableast.Table:
		r.table(n)
	default:
		r.children(n)
	}
}

func decodeMarkdownText(value []byte) []byte {
	value = util.UnescapePunctuations(value)
	value = util.ResolveNumericReferences(value)
	return util.ResolveEntityNames(value)
}

func (r *telegramRenderer) wrap(node ast.Node, tag string) {
	r.open(tag, "<"+tag+">")
	r.children(node)
	r.close(tag)
}

func (r *telegramRenderer) link(destination []byte, label func()) {
	target := string(util.URLEscape(destination, true))
	parsed, err := url.Parse(target)
	if err != nil || !isTelegramLink(parsed) {
		label()
		return
	}
	r.open("a", `<a href="`+html.EscapeString(target)+`">`)
	label()
	r.close("a")
}

func isTelegramLink(target *url.URL) bool {
	switch strings.ToLower(target.Scheme) {
	case "http", "https", "tg":
		return target.Hostname() != ""
	case "mailto":
		return target.Opaque != ""
	}
	return false
}

func (r *telegramRenderer) table(table *tableast.Table) {
	header := table.FirstChild()
	if header == nil {
		return
	}
	if header.NextSibling() == nil {
		for cell := header.FirstChild(); cell != nil; cell = cell.NextSibling() {
			if cell.PreviousSibling() != nil {
				r.writeText(" | ")
			}
			r.wrap(cell, "b")
		}
		return
	}
	// Standard Telegram messages have no table entity. Repeat the headers
	// beside each row's values so long cells can wrap on narrow screens.
	for row := header.NextSibling(); row != nil; row = row.NextSibling() {
		if row.PreviousSibling() != header {
			r.writeText("\n\n")
		}
		label := header.FirstChild()
		for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
			if cell.PreviousSibling() != nil {
				r.writeText("\n")
			}
			r.wrap(label, "b")
			r.writeText(": ")
			r.children(cell)
			label = label.NextSibling()
		}
	}
}

func (r *telegramRenderer) rawHTML(value string) {
	last := 0
	for _, match := range telegramRawTag.FindAllStringIndex(value, -1) {
		r.writeText(html.UnescapeString(value[last:match[0]]))
		tag := strings.ToLower(value[match[0]:match[1]])
		name := strings.Fields(strings.TrimSuffix(tag[1:], ">"))[0]
		if name[0] == '/' {
			r.close(name[1:])
		} else {
			r.open(name, tag)
		}
		last = match[1]
	}
	r.writeText(html.UnescapeString(value[last:]))
}

const maxTelegramChunk = 4000

func (r *telegramRenderer) writeText(value string) {
	for _, char := range value {
		escaped := ""
		switch char {
		case '&':
			escaped = "&amp;"
		case '<':
			escaped = "&lt;"
		case '>':
			escaped = "&gt;"
		}
		size := len(escaped)
		if escaped == "" {
			size = utf8.RuneLen(char)
		}
		if r.html.Len()+size+r.closeBytes > maxTelegramChunk {
			r.flush()
		}
		if escaped != "" {
			r.html.WriteString(escaped)
		} else {
			r.html.WriteRune(char)
		}
		r.plain.WriteRune(char)
	}
}

func (r *telegramRenderer) open(name, opening string) {
	closing := "</" + name + ">"
	// Leave room for escaped text after reopening active tags in a new message.
	const textRoom = len("&amp;")
	size := len(opening) + len(closing)
	if name == "code" && r.inLink() || r.openBytes+r.closeBytes+size+textRoom > maxTelegramChunk {
		opening, closing = "", ""
	} else if r.html.Len()+r.closeBytes+size+textRoom > maxTelegramChunk {
		r.flush()
	}
	r.tags = append(r.tags, telegramTag{name: name, open: opening, close: closing})
	r.html.WriteString(opening)
	r.openBytes += len(opening)
	r.closeBytes += len(closing)
}

func (r *telegramRenderer) inLink() bool {
	for _, tag := range r.tags {
		if tag.name == "a" && tag.open != "" {
			return true
		}
	}
	return false
}

func (r *telegramRenderer) close(name string) {
	last := len(r.tags) - 1
	if last < 0 || r.tags[last].name != name {
		r.writeText("</" + name + ">")
		return
	}
	tag := r.tags[last]
	r.tags = r.tags[:last]
	r.html.WriteString(tag.close)
	r.openBytes -= len(tag.open)
	r.closeBytes -= len(tag.close)
}

func (r *telegramRenderer) flush() {
	if strings.TrimSpace(r.plain.String()) != "" {
		for i := len(r.tags) - 1; i >= 0; i-- {
			r.html.WriteString(r.tags[i].close)
		}
		r.messages = append(r.messages, telegramMessage{html: r.html.String(), plain: r.plain.String()})
	}
	r.html.Reset()
	r.plain.Reset()
	for _, tag := range r.tags {
		r.html.WriteString(tag.open)
	}
}
