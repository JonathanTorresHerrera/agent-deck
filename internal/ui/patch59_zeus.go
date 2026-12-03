package ui

// Patch 59 (Zeus presentation). Zeus is the local model (OpenCode under a
// wrapper, a custom tool in config.toml), and the deck drew it as an
// afterthought:
//
//   - its row badge was a dim lowercase "z" and the legend called it "zeus";
//   - its preview section read "/ zeus @zeus" with "Not connected", always,
//     because the deck has no session ID to bind for it;
//   - its preview output was a mostly empty pane: OpenCode centres its screen
//     in the tmux pane, which is wider than the preview, so everything sat
//     past the right edge.
//
// Also here: in modern style (patch 57) a sub-session keeps its connector, so
// an indented row reads as a child and not as a misaligned one.

import (
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/charmbracelet/x/ansi"
)

// zeusModelLabel is what the preview names as the model behind Zeus.
const zeusModelLabel = "Zeus 1.0 · local, on Big Rig"

// isZeusTool reports whether a tool name is Zeus or its yolo variant.
func isZeusTool(tool string) bool {
	switch strings.TrimSpace(tool) {
	case "zeus", "zeus-yolo":
		return true
	}
	return false
}

// zeusSectionLabel is the preview's tool-section heading for a Zeus tool.
func zeusSectionLabel(tool string) string {
	if strings.TrimSpace(tool) == "zeus-yolo" {
		return "Zeus (yolo)"
	}
	return "Zeus"
}

// isCenteredTUITool reports whether a tool draws a centred full-screen TUI:
// OpenCode and any custom tool declared compatible with it.
func isCenteredTUITool(tool string) bool {
	tool = strings.TrimSpace(tool)
	if tool == "opencode" || isZeusTool(tool) {
		return true
	}
	if def := session.GetToolDef(tool); def != nil {
		return strings.EqualFold(strings.TrimSpace(def.CompatibleWith), "opencode")
	}
	return false
}

// sessionTreeGlyph is treeGlyph for a session row: modern style blanks the
// connector of a top-level session but keeps a nested child's. The elbow sits
// one cell right of the classic connector, directly under the parent's status
// glyph; modernSubChevron draws its arm in the chevron cell.
//
// nested is false for a sub-session drawn at group level (its parent is not
// in the list): a connector there would point at an unrelated row above.
func sessionTreeGlyph(nested bool, s string) string {
	if modernStyle && nested {
		return " └"
	}
	return treeGlyph(s)
}

// modernSubChevron fills a nested child's empty chevron cell with the
// connector's arm, so the line reaches the status glyph.
func modernSubChevron(nested bool, chevron string) string {
	if modernStyle && nested && chevron == " " {
		return TreeConnectorStyle.Render("─")
	}
	return chevron
}

// leadingBlankCells counts the cells of leading spaces in a captured line,
// ignoring escape sequences.
func leadingBlankCells(line string) (indent int, blank bool) {
	plain := ansi.Strip(line)
	trimmed := strings.TrimLeft(plain, " ")
	if strings.TrimSpace(trimmed) == "" {
		return 0, true
	}
	return len(plain) - len(trimmed), false
}

// reflowCenteredLines pulls each block of a centred screen back to the left
// edge. A block is a run of non-blank lines; it loses its own common indent,
// so its shape (a logo, an input box) is kept. Runs of blank lines collapse
// to one and leading blank lines go, so the screen's content is what fills
// the preview instead of its margins.
func reflowCenteredLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	flush := func(block []string, indent int) {
		for _, l := range block {
			if indent > 0 {
				l = ansi.Cut(l, indent, indent+ansi.StringWidth(l))
			}
			out = append(out, l)
		}
	}
	var block []string
	indent := 0
	pendingBlank := false
	for _, l := range lines {
		n, blank := leadingBlankCells(l)
		if blank {
			if len(block) > 0 {
				flush(block, indent)
				block = nil
			}
			pendingBlank = len(out) > 0
			continue
		}
		if len(block) == 0 {
			if pendingBlank {
				out = append(out, "")
				pendingBlank = false
			}
			indent = n
		} else if n < indent {
			indent = n
		}
		block = append(block, l)
	}
	if len(block) > 0 {
		flush(block, indent)
	}
	return out
}
