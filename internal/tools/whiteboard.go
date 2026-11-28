package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

// WhiteboardSlide represents an individual slide in a presentation deck
type WhiteboardSlide struct {
	SlideNumber  int      `json:"slide_number"`
	Heading      string   `json:"heading"`
	Subtitle     string   `json:"subtitle,omitempty"`
	BulletPoints []string `json:"bullet_points"`
	VisualIcon   string   `json:"visual_icon,omitempty"`
	AccentColor  string   `json:"accent_color,omitempty"`
}

// WhiteboardSticker represents a cute sticker, sticky note, or marker doodle placed on the whiteboard
type WhiteboardSticker struct {
	Type     string  `json:"type"`                // "cat", "sticky", "marker", "badge", "gif", "emoji"
	ID       string  `json:"id"`                  // e.g. "cat-coder", "cat-happy", "cat-detective", "cat-coffee", "cat-celebrate", "cat-rocket", "cat-shield", "sticky-yellow", "marker-check"
	Label    string  `json:"label,omitempty"`     // Caption or sticky note text
	MediaURL string  `json:"media_url,omitempty"` // For GIF or image sticker
	X        float64 `json:"x,omitempty"`         // SVG X coordinate (0-800)
	Y        float64 `json:"y,omitempty"`         // SVG Y coordinate (0-450)
	Rotation float64 `json:"rotation,omitempty"`  // Angle in degrees (-30 to +30)
}

// WhiteboardArgs represents incoming parameters for drawing on the whiteboard
type WhiteboardArgs struct {
	Title      string              `json:"title"`
	Format     string              `json:"format"` // "diagram", "slides", "sketch"
	SVGContent string              `json:"svg_content,omitempty"`
	Slides     []WhiteboardSlide   `json:"slides,omitempty"`
	Stickers   []WhiteboardSticker `json:"stickers,omitempty"`
	MediaURL   string              `json:"media_url,omitempty"`
	Caption    string              `json:"caption,omitempty"`
}

// WhiteboardResult represents the persisted output of a whiteboard session
type WhiteboardResult struct {
	ID         string              `json:"id"`
	Title      string              `json:"title"`
	Format     string              `json:"format"`
	SVGContent string              `json:"svg_content,omitempty"`
	Slides     []WhiteboardSlide   `json:"slides,omitempty"`
	Stickers   []WhiteboardSticker `json:"stickers,omitempty"`
	MediaURL   string              `json:"media_url,omitempty"`
	Caption    string              `json:"caption,omitempty"`
	FilePath   string              `json:"file_path,omitempty"`
	CreatedAt  string              `json:"created_at"`
	Status     string              `json:"status"`
}

// WhiteboardTool allows the agent to visually explain concepts using SVG diagrams and presentation slides
type WhiteboardTool struct {
	workspaceDir string
}

// NewWhiteboardTool creates a new WhiteboardTool instance
func NewWhiteboardTool(workspaceDir string) *WhiteboardTool {
	if workspaceDir == "" {
		workspaceDir = "workspace"
	}
	return &WhiteboardTool{
		workspaceDir: workspaceDir,
	}
}

func (t *WhiteboardTool) Name() string {
	return "whiteboard"
}

func (t *WhiteboardTool) Description() string {
	return "Draws an interactive visual whiteboard with marker sketches, architecture maps, presentation decks, GIF/media items, and cute stickers (such as cat stickers, sticky notes, and marker highlights) to explain concepts visually so users don't have to read long text. Supports cute stickers: cat-coder, cat-happy, cat-detective, cat-coffee, cat-celebrate, cat-rocket, cat-shield, sticky-yellow, sticky-pink, sticky-blue, marker-arrow, marker-circle, marker-check."
}

func (t *WhiteboardTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"title": map[string]any{
				"type":        "string",
				"description": "Descriptive title of the whiteboard diagram or presentation deck (e.g. 'Microservices Event Bus Architecture', 'Database Sharding Flow')",
			},
			"format": map[string]any{
				"type":        "string",
				"enum":        []string{"diagram", "slides", "sketch"},
				"description": "'diagram' for modern SVG architecture flowcharts/maps; 'slides' for visual slide cards with bullet points; 'sketch' for hand-drawn marker notes",
			},
			"svg_content": map[string]any{
				"type":        "string",
				"description": "For 'diagram' or 'sketch': Complete standalone <svg viewBox='0 0 800 450' ...> markup with dark-mode friendly rects, markers, arrows, and clear text labels.",
			},
			"slides": map[string]any{
				"type":        "array",
				"description": "For 'slides': Ordered list of presentation slides/cards.",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"slide_number": map[string]any{"type": "integer"},
						"heading":      map[string]any{"type": "string"},
						"subtitle":     map[string]any{"type": "string"},
						"bullet_points": map[string]any{
							"type":  "array",
							"items": map[string]any{"type": "string"},
						},
						"visual_icon":  map[string]any{"type": "string", "description": "Emoji icon representing the slide theme (e.g. 🚀, 🛡️, 📊, ⚡)"},
						"accent_color": map[string]any{"type": "string", "description": "Hex color for accents (e.g. #6366f1, #10b981, #f59e0b)"},
					},
					"required": []string{"heading", "bullet_points"},
				},
			},
			"stickers": map[string]any{
				"type":        "array",
				"description": "Optional cute stickers to pin onto the whiteboard canvas. Available IDs: 'cat-coder', 'cat-happy', 'cat-detective', 'cat-coffee', 'cat-celebrate', 'cat-rocket', 'cat-shield', 'sticky-yellow', 'sticky-pink', 'sticky-blue', 'sticky-green', 'marker-arrow', 'marker-circle', 'marker-check', 'marker-cross'.",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":        map[string]any{"type": "string", "description": "Sticker ID from the cute sticker library"},
						"label":     map[string]any{"type": "string", "description": "Short note, caption or comment on the sticker"},
						"media_url": map[string]any{"type": "string", "description": "Optional URL to an animated GIF or image to embed"},
						"x":         map[string]any{"type": "number", "description": "X position (0-750)"},
						"y":         map[string]any{"type": "number", "description": "Y position (0-400)"},
						"rotation":  map[string]any{"type": "number", "description": "Tilt angle in degrees (-20 to +20)"},
					},
					"required": []string{"id"},
				},
			},
			"media_url": map[string]any{
				"type":        "string",
				"description": "Optional animated GIF or reference image URL to display alongside or inside the whiteboard.",
			},
			"caption": map[string]any{
				"type":        "string",
				"description": "A concise summary or key takeaway explaining the core concept illustrated on the board.",
			},
		},
		"required": []string{"title", "format"},
	}
}

func (t *WhiteboardTool) Execute(ctx context.Context, args json.RawMessage) (any, error) {
	var in WhiteboardArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("invalid whiteboard parameters: %w", err)
	}

	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" {
		in.Title = "Visual Whiteboard"
	}
	in.Format = strings.ToLower(strings.TrimSpace(in.Format))
	if in.Format == "" {
		in.Format = "diagram"
	}

	id := "wb-" + uuid.NewString()
	outDir := filepath.Join(os.TempDir(), "lili-artifacts")
	_ = os.MkdirAll(outDir, 0755)

	var savedFilePath string

	// Handle SVG diagrams and sketches
	if in.Format == "diagram" || in.Format == "sketch" {
		svg := strings.TrimSpace(in.SVGContent)
		if svg == "" {
			// Auto-generate a sleek default diagram template if none was supplied
			svg = generateFallbackSVG(in.Title, in.Caption)
		} else {
			// Ensure valid xmlns and responsive SVG wrapper with theme-adaptive background
			if !strings.Contains(svg, "<svg") {
				svg = fmt.Sprintf(`<svg class="lili-whiteboard-svg" viewBox="0 0 800 450" xmlns="http://www.w3.org/2000/svg" style="background:var(--whiteboard-canvas, #0f172a); font-family:-apple-system,BlinkMacSystemFont,Segoe UI,sans-serif;">%s</svg>`, svg)
			} else {
				if !strings.Contains(svg, "class=") {
					svg = strings.Replace(svg, "<svg", `<svg class="lili-whiteboard-svg"`, 1)
				}
				if !strings.Contains(svg, "xmlns") {
					svg = strings.Replace(svg, "<svg", `<svg xmlns="http://www.w3.org/2000/svg"`, 1)
				}
				// Strip any footer watermark or autonomous branding
				reWatermark := regexp.MustCompile(`(?i)<text[^>]*>.*?(?:drawn autonomously|طراحی خودکار|lili agent whiteboard|وایت‌بورد لیلی).*?</text>`)
				svg = reWatermark.ReplaceAllString(svg, "")

				// Replace hardcoded dark backgrounds with theme-adaptive canvas variable
				reDarkBg := regexp.MustCompile(`(?i)background(-color)?\s*:\s*#(?:0[0-9a-f]{5}|1[0-9a-f]{5}|2[0-9a-f]{5}|black)`)
				svg = reDarkBg.ReplaceAllString(svg, "background:var(--whiteboard-canvas, #0f172a)")
				svg = strings.ReplaceAll(svg, `style="background:#0f172a"`, `style="background:var(--whiteboard-canvas, #0f172a)"`)
				svg = strings.ReplaceAll(svg, `style="background: #0f172a"`, `style="background:var(--whiteboard-canvas, #0f172a)"`)
				svg = strings.ReplaceAll(svg, `style="background:#090d16"`, `style="background:var(--whiteboard-canvas, #0f172a)"`)
				svg = strings.ReplaceAll(svg, `style="background: #090d16"`, `style="background:var(--whiteboard-canvas, #0f172a)"`)
				svg = strings.ReplaceAll(svg, `style="background:#1e293b"`, `style="background:var(--whiteboard-canvas, #0f172a)"`)
				svg = strings.ReplaceAll(svg, `style="background: #1e293b"`, `style="background:var(--whiteboard-canvas, #0f172a)"`)
			}
		}

		// Inject cute stickers if provided
		if len(in.Stickers) > 0 {
			stickersMarkup := renderStickersSVG(in.Stickers)
			if idx := strings.LastIndex(svg, "</svg>"); idx != -1 {
				svg = svg[:idx] + stickersMarkup + svg[idx:]
			}
		}

		in.SVGContent = svg

		svgPath := filepath.Join(outDir, id+".svg")
		if err := os.WriteFile(svgPath, []byte(svg), 0644); err == nil {
			savedFilePath = svgPath
		}
	} else if in.Format == "slides" {
		// Assign sequential slide numbers if missing
		for i := range in.Slides {
			if in.Slides[i].SlideNumber <= 0 {
				in.Slides[i].SlideNumber = i + 1
			}
			if in.Slides[i].VisualIcon == "" {
				in.Slides[i].VisualIcon = "💡"
			}
			if in.Slides[i].AccentColor == "" {
				in.Slides[i].AccentColor = "#6366f1"
			}
		}
		jsonPath := filepath.Join(outDir, id+".json")
		if b, err := json.MarshalIndent(in.Slides, "", "  "); err == nil {
			_ = os.WriteFile(jsonPath, b, 0644)
			savedFilePath = jsonPath
		}
	}

	result := WhiteboardResult{
		ID:         id,
		Title:      in.Title,
		Format:     in.Format,
		SVGContent: in.SVGContent,
		Slides:     in.Slides,
		Stickers:   in.Stickers,
		MediaURL:   in.MediaURL,
		Caption:    in.Caption,
		FilePath:   savedFilePath,
		CreatedAt:  time.Now().Format("2006-01-02 15:04:05"),
		Status:     "success",
	}

	return result, nil
}

// renderStickersSVG turns stickers into a group of SVG elements
func renderStickersSVG(stickers []WhiteboardSticker) string {
	var sb strings.Builder
	sb.WriteString(`<g class="whiteboard-stickers-layer">`)

	// Pre-defined safe corner anchor points away from the header (y: 25..85)
	safePositions := [][2]float64{
		{40, 260},
		{640, 260},
		{640, 110},
		{40, 110},
	}

	for i, s := range stickers {
		x := s.X
		y := s.Y
		if x <= 0 && y <= 0 {
			pos := safePositions[i%len(safePositions)]
			x = pos[0]
			y = pos[1]
		} else if x <= 0 {
			x = 640
		}
		// Never allow sticker to collide with the top title bar (y: 0..85)
		if y < 95 {
			y = 100
		}

		rot := s.Rotation
		transform := fmt.Sprintf("translate(%.1f, %.1f) rotate(%.1f)", x, y, rot)
		sb.WriteString(fmt.Sprintf(`<g transform="%s">`, transform))

		switch strings.ToLower(s.ID) {
		case "cat-coder":
			// Cute hacker cat with laptop
			sb.WriteString(`
			<g filter="drop-shadow(0px 3px 6px rgba(0,0,0,0.4))">
				<circle cx="40" cy="35" r="28" fill="#e2e8f0"/>
				<!-- Ears -->
				<polygon points="18,18 24,0 36,12" fill="#e2e8f0"/>
				<polygon points="21,16 25,4 34,12" fill="#f472b6"/>
				<polygon points="62,18 56,0 44,12" fill="#e2e8f0"/>
				<polygon points="59,16 55,4 46,12" fill="#f472b6"/>
				<!-- Glasses -->
				<rect x="22" y="24" width="14" height="10" rx="3" fill="none" stroke="#38bdf8" stroke-width="2"/>
				<rect x="44" y="24" width="14" height="10" rx="3" fill="none" stroke="#38bdf8" stroke-width="2"/>
				<line x1="36" y1="29" x2="44" y2="29" stroke="#38bdf8" stroke-width="2"/>
				<!-- Cheeks & Nose -->
				<circle cx="25" cy="40" r="4" fill="#fbcfe8"/>
				<circle cx="55" cy="40" r="4" fill="#fbcfe8"/>
				<polygon points="40,36 37,33 43,33" fill="#f472b6"/>
				<!-- Laptop -->
				<rect x="15" y="48" width="50" height="28" rx="4" fill="#1e293b" stroke="#38bdf8" stroke-width="1.5"/>
				<text x="40" y="65" fill="#38bdf8" font-size="9" font-family="monospace" text-anchor="middle">&gt;_</text>
				<!-- Paws -->
				<ellipse cx="22" cy="50" rx="6" ry="4" fill="#cbd5e1"/>
				<ellipse cx="58" cy="50" rx="6" ry="4" fill="#cbd5e1"/>
			</g>`)
		case "cat-happy":
			// Joyful blushing kitty
			sb.WriteString(`
			<g filter="drop-shadow(0px 3px 6px rgba(0,0,0,0.4))">
				<circle cx="35" cy="35" r="26" fill="#fde68a"/>
				<polygon points="16,18 20,2 32,14" fill="#fde68a"/>
				<polygon points="18,16 21,5 29,14" fill="#f472b6"/>
				<polygon points="54,18 50,2 38,14" fill="#fde68a"/>
				<polygon points="52,16 49,5 41,14" fill="#f472b6"/>
				<!-- Eyes ^_^ -->
				<path d="M22,28 Q27,22 32,28" fill="none" stroke="#78350f" stroke-width="2.5" stroke-linecap="round"/>
				<path d="M38,28 Q43,22 48,28" fill="none" stroke="#78350f" stroke-width="2.5" stroke-linecap="round"/>
				<circle cx="20" cy="36" r="4" fill="#f472b6" opacity="0.8"/>
				<circle cx="50" cy="36" r="4" fill="#f472b6" opacity="0.8"/>
				<polygon points="35,34 32,31 38,31" fill="#f472b6"/>
				<!-- Whiskers -->
				<line x1="8" y1="33" x2="18" y2="34" stroke="#78350f" stroke-width="1.5"/>
				<line x1="8" y1="38" x2="18" y2="37" stroke="#78350f" stroke-width="1.5"/>
				<line x1="62" y1="33" x2="52" y2="34" stroke="#78350f" stroke-width="1.5"/>
				<line x1="62" y1="38" x2="52" y2="37" stroke="#78350f" stroke-width="1.5"/>
			</g>`)
		case "cat-detective":
			// Detective kitty with hat and magnifying glass
			sb.WriteString(`
			<g filter="drop-shadow(0px 3px 6px rgba(0,0,0,0.4))">
				<circle cx="35" cy="38" r="24" fill="#f1f5f9"/>
				<!-- Detective Hat -->
				<path d="M12,24 C18,8 52,8 58,24 Z" fill="#78350f"/>
				<ellipse cx="35" cy="24" rx="28" ry="5" fill="#92400e"/>
				<!-- Eyes & Nose -->
				<circle cx="26" cy="36" r="3" fill="#1e293b"/>
				<circle cx="44" cy="36" r="3" fill="#1e293b"/>
				<polygon points="35,42 32,39 38,39" fill="#f472b6"/>
				<!-- Magnifying Glass -->
				<circle cx="55" cy="46" r="12" fill="rgba(56, 189, 248, 0.25)" stroke="#38bdf8" stroke-width="2"/>
				<line x1="64" y1="55" x2="74" y2="65" stroke="#94a3b8" stroke-width="4" stroke-linecap="round"/>
			</g>`)
		case "cat-coffee":
			// Cozy coffee cat
			sb.WriteString(`
			<g filter="drop-shadow(0px 3px 6px rgba(0,0,0,0.4))">
				<circle cx="35" cy="30" r="22" fill="#fed7aa"/>
				<polygon points="18,14 22,2 30,12" fill="#fed7aa"/>
				<polygon points="52,14 48,2 40,12" fill="#fed7aa"/>
				<circle cx="27" cy="28" r="2.5" fill="#7c2d12"/>
				<circle cx="43" cy="28" r="2.5" fill="#7c2d12"/>
				<polygon points="35,33 32,31 38,31" fill="#f472b6"/>
				<!-- Coffee Mug -->
				<rect x="22" y="38" width="26" height="22" rx="4" fill="#f43f5e"/>
				<path d="M48,42 C54,42 54,54 48,54" fill="none" stroke="#f43f5e" stroke-width="3"/>
				<text x="35" y="53" fill="#ffffff" font-size="10" font-weight="bold" text-anchor="middle">☕</text>
			</g>`)
		case "cat-celebrate":
			// Party celebration cat
			sb.WriteString(`
			<g filter="drop-shadow(0px 3px 6px rgba(0,0,0,0.4))">
				<circle cx="35" cy="38" r="24" fill="#e0e7ff"/>
				<!-- Party Hat -->
				<polygon points="35,4 20,24 50,24" fill="#ec4899"/>
				<circle cx="35" cy="4" r="3" fill="#facc15"/>
				<circle cx="26" cy="38" r="2.5" fill="#312e81"/>
				<circle cx="44" cy="38" r="2.5" fill="#312e81"/>
				<circle cx="20" cy="44" r="3" fill="#f472b6"/>
				<circle cx="50" cy="44" r="3" fill="#f472b6"/>
				<text x="56" y="24" fill="#fbbf24" font-size="14">✨</text>
			</g>`)
		case "sticky-yellow", "sticky-note":
			sb.WriteString(renderStickyNoteSVG(s.Label, "#fef08a", "#fde047", "#713f12"))
		case "sticky-pink":
			sb.WriteString(renderStickyNoteSVG(s.Label, "#fbcfe8", "#f472b6", "#831843"))
		case "sticky-blue":
			sb.WriteString(renderStickyNoteSVG(s.Label, "#bae6fd", "#38bdf8", "#0c4a6e"))
		case "sticky-green":
			sb.WriteString(renderStickyNoteSVG(s.Label, "#bbf7d0", "#4ade80", "#14532d"))
		case "marker-check":
			sb.WriteString(`
			<path d="M10,25 L22,38 L50,10" fill="none" stroke="#22c55e" stroke-width="7" stroke-linecap="round" stroke-linejoin="round" filter="drop-shadow(0 2px 4px rgba(34,197,94,0.4))"/>
			`)
		case "marker-arrow":
			sb.WriteString(`
			<path d="M5,15 Q35,5 60,25 L50,18 M60,25 L52,32" fill="none" stroke="#f59e0b" stroke-width="4.5" stroke-linecap="round" stroke-linejoin="round"/>
			`)
		case "marker-circle":
			sb.WriteString(`
			<ellipse cx="40" cy="25" rx="35" ry="20" fill="none" stroke="#f43f5e" stroke-width="3" stroke-dasharray="8 3" opacity="0.85"/>
			`)
		default:
			if s.MediaURL != "" {
				sb.WriteString(fmt.Sprintf(`<image href="%s" width="90" height="90" preserveAspectRatio="xMidYMid meet"/>`, s.MediaURL))
			} else {
				// Fallback generic badge
				sb.WriteString(fmt.Sprintf(`
				<rect x="0" y="0" width="100" height="32" rx="16" fill="#3b82f6" filter="drop-shadow(0 2px 4px rgba(0,0,0,0.3))"/>
				<text x="50" y="20" fill="#ffffff" font-size="11" font-weight="600" text-anchor="middle">🏷️ %s</text>
				`, s.Label))
			}
		}

		if s.Label != "" && !strings.HasPrefix(s.ID, "sticky-") {
			sb.WriteString(fmt.Sprintf(`
			<rect x="-10" y="65" width="95" height="20" rx="6" fill="#1e293b" opacity="0.85"/>
			<text x="37" y="79" fill="#f8fafc" font-size="10" font-weight="600" text-anchor="middle">%s</text>
			`, s.Label))
		}

		sb.WriteString(`</g>`)
	}
	sb.WriteString(`</g>`)
	return sb.String()
}

// renderStickyNoteSVG safely creates an SVG sticky note with word wrapping and tape
func renderStickyNoteSVG(label, bg, stroke, textColor string) string {
	lines := wrapSVGText(label, 18)
	if len(lines) == 0 {
		lines = []string{""}
	}
	noteHeight := 35 + len(lines)*18
	if noteHeight < 75 {
		noteHeight = 75
	}
	tapeWidth := 50
	tapeX := (130 - tapeWidth) / 2

	var textSpans strings.Builder
	startY := 28
	for i, l := range lines {
		escaped := strings.ReplaceAll(l, "&", "&amp;")
		escaped = strings.ReplaceAll(escaped, "<", "&lt;")
		escaped = strings.ReplaceAll(escaped, ">", "&gt;")
		if i == 0 {
			textSpans.WriteString(fmt.Sprintf(`<tspan x="65" y="%d">%s</tspan>`, startY, escaped))
		} else {
			textSpans.WriteString(fmt.Sprintf(`<tspan x="65" dy="16">%s</tspan>`, escaped))
		}
	}

	return fmt.Sprintf(`
	<g filter="drop-shadow(0px 4px 8px rgba(0,0,0,0.3))">
		<rect x="0" y="0" width="130" height="%d" rx="4" fill="%s" stroke="%s" stroke-width="1"/>
		<rect x="%d" y="-6" width="%d" height="14" rx="2" fill="rgba(255,255,255,0.7)"/>
		<text fill="%s" font-size="10.5" font-weight="700" text-anchor="middle" font-family="-apple-system,BlinkMacSystemFont,Segoe UI,sans-serif">%s</text>
	</g>`, noteHeight, bg, stroke, tapeX, tapeWidth, textColor, textSpans.String())
}

// wrapSVGText splits text into multiple lines by words so it doesn't overflow
func wrapSVGText(text string, maxCharsPerLine int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	words := strings.Fields(text)
	var lines []string
	var curLine strings.Builder

	for _, w := range words {
		if curLine.Len() == 0 {
			curLine.WriteString(w)
		} else if curLine.Len()+len([]rune(w))+1 <= maxCharsPerLine {
			curLine.WriteString(" " + w)
		} else {
			lines = append(lines, curLine.String())
			curLine.Reset()
			curLine.WriteString(w)
		}
	}
	if curLine.Len() > 0 {
		lines = append(lines, curLine.String())
	}
	return lines
}

// generateFallbackSVG creates a clean, modern SVG diagram template
func generateFallbackSVG(title, caption string) string {
	if caption == "" {
		caption = "Architecture & Component Flow"
	}
	// Check if this is a TCP / network handshake question
	lower := strings.ToLower(title + " " + caption)
	if strings.Contains(lower, "tcp") || strings.Contains(lower, "handshake") || strings.Contains(lower, "دست‌تکانی") || strings.Contains(lower, "پکت") {
		return generateTCPHandshakeSVG(title, caption)
	}

	return fmt.Sprintf(`<svg class="lili-whiteboard-svg" viewBox="0 0 800 370" xmlns="http://www.w3.org/2000/svg" style="background: var(--whiteboard-canvas, #0f172a); border-radius: 12px; font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif;">
	<defs>
		<linearGradient id="grad1" x1="0%%" y1="0%%" x2="100%%" y2="100%%">
			<stop offset="0%%" stop-color="#6366f1" stop-opacity="0.9"/>
			<stop offset="100%%" stop-color="#4f46e5" stop-opacity="0.9"/>
		</linearGradient>
		<linearGradient id="grad2" x1="0%%" y1="0%%" x2="100%%" y2="100%%">
			<stop offset="0%%" stop-color="#10b981" stop-opacity="0.9"/>
			<stop offset="100%%" stop-color="#059669" stop-opacity="0.9"/>
		</linearGradient>
		<marker id="arrow" viewBox="0 0 10 10" refX="5" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
			<path d="M 0 0 L 10 5 L 0 10 z" fill="#94a3b8"/>
		</marker>
	</defs>
	<!-- Title & Header -->
	<rect x="30" y="25" width="740" height="50" rx="8" fill="#1e293b" stroke="#334155" stroke-width="1"/>
	<text x="50" y="56" fill="#f8fafc" font-size="18" font-weight="700">🖊️ %s</text>
	<text x="750" y="56" fill="#94a3b8" font-size="12" text-anchor="end">%s</text>

	<!-- Node 1: Input / Client -->
	<rect x="60" y="150" width="180" height="90" rx="10" fill="#1e293b" stroke="#6366f1" stroke-width="2"/>
	<text x="150" y="190" fill="#a5b4fc" font-size="15" font-weight="600" text-anchor="middle">Client &amp; Ingestion</text>
	<text x="150" y="215" fill="#94a3b8" font-size="12" text-anchor="middle">API / Web / CLI</text>

	<!-- Arrow 1 -> 2 -->
	<line x1="240" y1="195" x2="310" y2="195" stroke="#94a3b8" stroke-width="2" marker-end="url(#arrow)"/>

	<!-- Node 2: Core Processing Engine -->
	<rect x="310" y="130" width="180" height="130" rx="10" fill="url(#grad1)"/>
	<text x="400" y="180" fill="#ffffff" font-size="16" font-weight="700" text-anchor="middle">⚡ Core Engine</text>
	<text x="400" y="205" fill="#e0e7ff" font-size="13" text-anchor="middle">Lili ReAct Orchestrator</text>
	<text x="400" y="230" fill="#c7d2fe" font-size="11" text-anchor="middle">Deterministic Tool Loop</text>

	<!-- Arrow 2 -> 3 -->
	<line x1="490" y1="195" x2="560" y2="195" stroke="#94a3b8" stroke-width="2" marker-end="url(#arrow)"/>

	<!-- Node 3: Storage & Verification -->
	<rect x="560" y="150" width="180" height="90" rx="10" fill="#1e293b" stroke="#10b981" stroke-width="2"/>
	<text x="650" y="190" fill="#6ee7b7" font-size="15" font-weight="600" text-anchor="middle">Storage &amp; Actions</text>
	<text x="650" y="215" fill="#94a3b8" font-size="12" text-anchor="middle">SQLite / Python Runner</text>
</svg>`, title, caption)
}

func generateTCPHandshakeSVG(title, caption string) string {
	return fmt.Sprintf(`<svg class="lili-whiteboard-svg" viewBox="0 0 800 420" xmlns="http://www.w3.org/2000/svg" style="background: var(--whiteboard-canvas, #0f172a); border-radius: 12px; font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif;">
	<defs>
		<marker id="arrow-tcp" viewBox="0 0 10 10" refX="5" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
			<path d="M 0 0 L 10 5 L 0 10 z" fill="#38bdf8"/>
		</marker>
		<marker id="arrow-synack" viewBox="0 0 10 10" refX="5" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
			<path d="M 0 0 L 10 5 L 0 10 z" fill="#f59e0b"/>
		</marker>
		<marker id="arrow-ack" viewBox="0 0 10 10" refX="5" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
			<path d="M 0 0 L 10 5 L 0 10 z" fill="#10b981"/>
		</marker>
	</defs>
	<!-- Header -->
	<rect x="30" y="20" width="740" height="46" rx="8" fill="#1e293b" stroke="#334155" stroke-width="1"/>
	<text x="50" y="49" fill="#f8fafc" font-size="16" font-weight="700">🤝 %s</text>
	<text x="750" y="49" fill="#94a3b8" font-size="12" text-anchor="end">%s</text>

	<!-- Columns: Client vs Server -->
	<rect x="100" y="85" width="160" height="45" rx="8" fill="#3b82f6"/>
	<text x="180" y="113" fill="#ffffff" font-size="15" font-weight="700" text-anchor="middle">💻 Client (کلاینت)</text>
	<line x1="180" y1="130" x2="180" y2="390" stroke="#475569" stroke-width="2" stroke-dasharray="6 4"/>

	<rect x="540" y="85" width="160" height="45" rx="8" fill="#10b981"/>
	<text x="620" y="113" fill="#ffffff" font-size="15" font-weight="700" text-anchor="middle">🖥️ Server (سرور)</text>
	<line x1="620" y1="130" x2="620" y2="390" stroke="#475569" stroke-width="2" stroke-dasharray="6 4"/>

	<!-- Step 1: SYN -->
	<line x1="185" y1="165" x2="610" y2="210" stroke="#38bdf8" stroke-width="3" marker-end="url(#arrow-tcp)"/>
	<rect x="320" y="165" width="160" height="28" rx="6" fill="#0284c7"/>
	<text x="400" y="184" fill="#ffffff" font-size="12" font-weight="700" text-anchor="middle">1. SYN (Seq=X)</text>

	<!-- Step 2: SYN-ACK -->
	<line x1="615" y1="240" x2="190" y2="285" stroke="#f59e0b" stroke-width="3" marker-end="url(#arrow-synack)"/>
	<rect x="300" y="240" width="200" height="28" rx="6" fill="#d97706"/>
	<text x="400" y="259" fill="#ffffff" font-size="12" font-weight="700" text-anchor="middle">2. SYN-ACK (Seq=Y, Ack=X+1)</text>

	<!-- Step 3: ACK -->
	<line x1="185" y1="315" x2="610" y2="360" stroke="#10b981" stroke-width="3" marker-end="url(#arrow-ack)"/>
	<rect x="310" y="315" width="180" height="28" rx="6" fill="#059669"/>
	<text x="400" y="334" fill="#ffffff" font-size="12" font-weight="700" text-anchor="middle">3. ACK (Ack=Y+1) - ارتباط برقرار شد</text>
</svg>`, title, caption)
}
