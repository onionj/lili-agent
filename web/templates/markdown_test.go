package templates

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestRenderMarkdown_XSS_Safety(t *testing.T) {
	malicious := `<script>alert('pwned')</script><img src="x" onerror="alert(1)"/>`
	comp := RenderMarkdown(malicious)
	var buf bytes.Buffer
	if err := comp.Render(context.Background(), &buf); err != nil {
		t.Fatalf("failed to render: %v", err)
	}
	out := buf.String()
	if strings.Contains(out, "<script") || strings.Contains(out, "<img") {
		t.Errorf("XSS payload was not sanitized: %s", out)
	}
	if !strings.Contains(out, "&lt;script&gt;") {
		t.Errorf("expected escaped script, got: %s", out)
	}
}

func TestRenderMarkdown_Formatting(t *testing.T) {
	input := "توانایی‌ها:\n\n- **کد و شل**: اجرا و دیباگ Python و Bash.\n- **وب**: جستجو لایو.\n\n```python\nprint(123)\n```"
	comp := RenderMarkdown(input)
	var buf bytes.Buffer
	if err := comp.Render(context.Background(), &buf); err != nil {
		t.Fatalf("failed to render: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "کد و شل</strong>") {
		t.Errorf("bold was not formatted: %s", out)
	}
	if !strings.Contains(out, "<ul") || !strings.Contains(out, `<li dir="auto">`) {
		t.Errorf("bullet list was not formatted: %s", out)
	}
	if !strings.Contains(out, "print(123)") {
		t.Errorf("code block was not formatted: %s", out)
	}
}

func TestRenderMarkdownSetsDirectionPerTextBlock(t *testing.T) {
	const input = "متن فارسی\nEnglish text\n\n> نقل قول\n\n" +
		"```go\nfmt.Println(\"سلام\")\n```"
	var out bytes.Buffer
	if err := RenderMarkdown(input).Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<div class="markdown-line" dir="auto">متن فارسی</div>`,
		`<div class="markdown-line" dir="auto">English text</div>`,
		`<blockquote dir="auto"`,
		`<pre class="tool-code-pre" dir="ltr"`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %s", want, out.String())
		}
	}
}

func TestRenderMarkdownListMarkers(t *testing.T) {
	const input = "• فهرست\n\n100. One hundred\n\n3.14 is pi"
	var out bytes.Buffer
	if err := RenderMarkdown(input).Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<li dir="auto">فهرست</li>`,
		`<li dir="auto">One hundred</li>`,
		`<div class="markdown-line" dir="auto">3.14 is pi</div>`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %s", want, out.String())
		}
	}
}

func TestRenderMarkdown_RawSVG_Collapse(t *testing.T) {
	input := "<svg viewBox=\"0 0 100 100\"><circle cx=\"50\" cy=\"50\" r=\"40\"/></svg>"
	comp := RenderMarkdown(input)
	var buf bytes.Buffer
	if err := comp.Render(context.Background(), &buf); err != nil {
		t.Fatalf("failed to render: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "<details class=\"svg-raw-collapse\"") {
		t.Errorf("raw svg was not collapsed into details box: %s", out)
	}
}

func TestRenderMarkdownLinksAndBilingualTable(t *testing.T) {
	input := "این [لینک **مستندات**](https://example.com/a_(b)?x=1&y=2) را ببین.\n\n" +
		"| ستون | Value |\n| --- | --- |\n| سیب | `42` |\n\n" +
		"[لینک نامعتبر](javascript:alert%281%29) ![Remote image](https://example.com/image.jpg)\n\n```text\n[code](https://example.com)\n```"
	var out bytes.Buffer
	if err := RenderMarkdown(input).Render(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{`<a href="https://example.com/a_(b)?x=1&amp;y=2">لینک <strong>مستندات</strong></a>`, "<table>", "<th", "سیب</td>", "[code](https://example.com)"} {
		if !strings.Contains(out.String(), expected) {
			t.Errorf("missing %q in %s", expected, out.String())
		}
	}
	if strings.Contains(out.String(), `href="javascript:`) || strings.Contains(out.String(), "<img") {
		t.Fatal("unsafe href")
	}
}
