package cmd

import (
	"strings"
	"unicode/utf8"

	"github.com/acpldev/gbx/internal/locale"
	tui "github.com/grindlemire/go-tui"
)

func (m *AdvancedConfigModel) bodyWidth() int { return max(m.panelWidth()-6, 1) }

func (m *AdvancedConfigModel) splitActions() bool {
	return m.bodyWidth() < 38
}

func (m *AdvancedConfigModel) stepperRow(label, value string, selected bool) *tui.Element {
	if m.bodyWidth() >= 48 {
		return stepperRow(label, value, selected)
	}
	if label == "Context & Compact" {
		label = "Context"
	}
	if label == "上下文与压缩" {
		label = "上下文"
	}
	if label == "Default Model" {
		label = "Default"
	}
	pad := max(tui.StringWidth(label)+1, 9)
	style := stPurple
	prefix := "  "
	if selected {
		style = stSelected
		prefix = "> "
	}
	return line(span(prefix, style), span(label+strings.Repeat(" ", pad-tui.StringWidth(label))+" ", style),
		span(truncateMiddle(value, max(m.bodyWidth()-pad-3, 1)), style))
}

func (m *AdvancedConfigModel) kvRow(label string, value tui.TextSpan) *tui.Element {
	if m.bodyWidth() >= 48 {
		return kvRow(label, value)
	}
	pad := max(tui.StringWidth(label)+1, 9)
	value.Text = truncateMiddle(value.Text, max(m.bodyWidth()-pad-3, 1))
	return line(span("  "+label+strings.Repeat(" ", pad-tui.StringWidth(label))+" ", tui.NewStyle()), value)
}

func (m *AdvancedConfigModel) pickerHeight(modelsDev bool) int {
	if m.height <= 0 {
		return filterViewHeight
	}
	chrome := 11
	if modelsDev {
		chrome = 12
	}
	// Compact overlays have no inner padding, gaps or separate scroll hints.
	if m.height < 18 {
		chrome = 6
		if modelsDev {
			chrome = 5
		}
	}
	return min(filterViewHeight, max(m.height-chrome, 1))
}

func pickerWindow(cursor, offset, count, height int) int {
	if count == 0 {
		return 0
	}
	if cursor < offset {
		offset = cursor
	}
	if cursor >= offset+height {
		offset = cursor - height + 1
	}
	return min(max(offset, 0), max(count-height, 0))
}

func (m *AdvancedConfigModel) keepPickersVisible() {
	m.modelsDevWindow = pickerWindow(m.modelsDevCursor, m.modelsDevWindow, len(m.modelsDevFiltered), m.pickerHeight(true))
	m.defaultModelWindow = pickerWindow(m.defaultModelCursor, m.defaultModelWindow, len(m.defaultModelFiltered), m.pickerHeight(true))
}

// fitElementText preserves span styles while bounding a row to terminal cells.
// A long value never expands the panel or pushes its right border off screen.
func fitElementText(e *tui.Element, width int) {
	spans := e.RichText()
	if len(spans) == 0 {
		if tui.StringWidth(e.Text()) > width {
			e.SetText(truncateMiddle(e.Text(), width))
		}
		return
	}
	remaining := width
	fit := make([]tui.TextSpan, 0, len(spans))
	for _, s := range spans {
		if remaining <= 0 {
			break
		}
		if tui.StringWidth(s.Text) > remaining {
			leading := len(s.Text) - len(strings.TrimLeft(s.Text, " \t"))
			padding := min(leading, remaining)
			s.Text = s.Text[:padding] + truncateMiddle(s.Text[leading:], remaining-padding)
		}
		remaining -= tui.StringWidth(s.Text)
		fit = append(fit, s)
	}
	e.SetRichText(fit...)
}

// editViewport keeps the trailing insertion cursor visible; the full value
// remains in state and is saved unchanged.
func editViewport(text string, width int) string {
	return editViewportAt(text, utf8.RuneCountInString(text), width)
}

// editViewportAt renders text with the insertion cursor at rune index cursor
// (clamped to [0, len([]rune(text))]), sliding the horizontal and vertical
// viewport windows so the cursor stays visible within width terminal cells.
func editViewportAt(text string, cursor, width int) string {
	runes := []rune(text)
	cursor = min(max(cursor, 0), len(runes))

	lines := [][]rune{{}}
	cursorLine := 0
	cursorCol := 0
	for i, r := range runes {
		if i == cursor {
			cursorLine = len(lines) - 1
			cursorCol = len(lines[cursorLine])
		}
		if r == '\n' {
			lines = append(lines, nil)
			continue
		}
		lines[len(lines)-1] = append(lines[len(lines)-1], r)
	}
	if cursor == len(runes) {
		cursorLine = len(lines) - 1
		cursorCol = len(lines[cursorLine])
	}

	if len(lines) > 3 {
		startLine := max(cursorLine-2, 0)
		if startLine+3 > len(lines) {
			startLine = len(lines) - 3
		}
		lines = lines[startLine : startLine+3]
		cursorLine -= startLine
	}

	out := make([]string, len(lines))
	for i, lineRunes := range lines {
		if i != cursorLine {
			out[i] = truncateMiddle(string(lineRunes), max(width, 0))
			continue
		}
		out[i] = formatCursorLineViewport(lineRunes, cursorCol, width)
	}
	return strings.Join(out, "\n")
}

func formatCursorLineViewport(runes []rune, cursorCol, width int) string {
	if width <= 0 {
		return ""
	}
	const cursorGlyph = "▏"
	const ellipsis = "…"
	cursorW := tui.StringWidth(cursorGlyph)
	if width <= cursorW {
		return cursorGlyph
	}
	n := len(runes)
	cursorCol = min(max(cursorCol, 0), n)
	budget := width - cursorW

	widths := make([]int, n)
	totalW := 0
	for i, r := range runes {
		w := tui.StringWidth(string(r))
		widths[i] = w
		totalW += w
	}
	if totalW <= budget {
		return string(runes[:cursorCol]) + cursorGlyph + string(runes[cursorCol:])
	}

	ellipsisW := tui.StringWidth(ellipsis)
	avail := func(lo, hi int) int {
		rem := budget
		if lo > 0 {
			rem -= ellipsisW
		}
		if hi < n {
			rem -= ellipsisW
		}
		return rem
	}

	lo, hi := cursorCol, cursorCol
	used := 0
	usedLeft := 0
	leftTarget := max((budget-2*ellipsisW)/2, 1)

	// 1. Expand left up to a balanced share of the viewport.
	for lo > 0 {
		w := widths[lo-1]
		if usedLeft+w > leftTarget || used+w > avail(lo-1, hi) {
			break
		}
		lo--
		used += w
		usedLeft += w
	}
	// 2. Expand right to fill the remaining budget after the cursor.
	for hi < n {
		w := widths[hi]
		if used+w > avail(lo, hi+1) {
			break
		}
		hi++
		used += w
	}
	// 3. When the cursor is near the end (hi == n), reclaim remaining space on the left.
	for lo > 0 {
		w := widths[lo-1]
		if used+w > avail(lo-1, hi) {
			break
		}
		lo--
		used += w
	}

	var b strings.Builder
	renderedW := cursorW + used
	if lo > 0 && renderedW+ellipsisW <= width {
		b.WriteString(ellipsis)
		renderedW += ellipsisW
	}
	b.WriteString(string(runes[lo:cursorCol]))
	b.WriteString(cursorGlyph)
	b.WriteString(string(runes[cursorCol:hi]))
	if hi < n && renderedW+ellipsisW <= width {
		b.WriteString(ellipsis)
	}
	return b.String()
}

// editSingleLineViewport formats a single-line text editor so the trailing
// insertion cursor stays visible without wrapping onto extra lines.
func editSingleLineViewport(text string, width int) string {
	return editSingleLineViewportAt(text, utf8.RuneCountInString(text), width)
}

// editSingleLineViewportAt formats a single-line text editor with the cursor at
// rune index cursor without wrapping onto extra lines.
func editSingleLineViewportAt(text string, cursor, width int) string {
	text = strings.NewReplacer("\n", " ", "\r", " ").Replace(text)
	return editViewportAt(text, cursor, width)
}

func (m *AdvancedConfigModel) wrapPicker(body *tui.Element) *tui.Element {
	rows := body.Children()
	compact := m.height > 0 && m.height < 18
	if compact {
		// Remove blank separators and the optional above/below hints. The
		// selection position remains visible in the footer.
		body = tui.New(tui.WithDisplay(tui.DisplayFlex), tui.WithDirection(tui.Column), tui.WithWrap(false))
		for _, row := range rows {
			text := row.Text()
			for _, s := range row.RichText() {
				text += s.Text
			}
			if strings.TrimSpace(text) == "" || strings.Contains(text, " more above ") || strings.Contains(text, " more below ") {
				continue
			}
			fitElementText(row, m.bodyWidth())
			body.AddChild(row)
		}
	} else {
		for _, row := range rows {
			fitElementText(row, max(m.bodyWidth()-2, 1))
		}
	}
	return panelWrap(body, m.panelWidth())
}

func (m *AdvancedConfigModel) smallTerminalView() *tui.Element {
	return smallTerminalView(m.width, m.height)
}

func smallTerminalView(width, height int) *tui.Element {
	root := tui.New(tui.WithDisplay(tui.DisplayFlex), tui.WithDirection(tui.Column), tui.WithWrap(false))
	for i, text := range []string{locale.T("窗口过小", "Terminal too small"), locale.T("请放大至 32×8", "Resize to 32x8"), "Esc / Ctrl+C"} {
		if i >= height {
			break
		}
		root.AddChild(plainLine(truncateMiddle(text, width)))
	}
	return root
}
