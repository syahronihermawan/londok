package tui

import (
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// palette is the TUI's colors for a dark or a light terminal. Colors are
// given in full; Bubble Tea reduces them to what the terminal supports.
type palette struct {
	accent, green, yellow, red, magenta, cyan, muted, border, selection, base color.Color
}

var (
	darkPalette = palette{
		accent: lipgloss.Color("#7aa2f7"), green: lipgloss.Color("#9ece6a"), yellow: lipgloss.Color("#e0af68"),
		red: lipgloss.Color("#f7768e"), magenta: lipgloss.Color("#bb9af7"), cyan: lipgloss.Color("#7dcfff"),
		muted: lipgloss.Color("#737aa2"), border: lipgloss.Color("#3b4261"), selection: lipgloss.Color("#283457"),
		base: lipgloss.Color("#1a1b26"),
	}
	lightPalette = palette{
		accent: lipgloss.Color("#2e7de9"), green: lipgloss.Color("#387068"), yellow: lipgloss.Color("#8c6c3e"),
		red: lipgloss.Color("#d20f39"), magenta: lipgloss.Color("#9854f1"), cyan: lipgloss.Color("#007197"),
		muted: lipgloss.Color("#6172b0"), border: lipgloss.Color("#a8aecb"), selection: lipgloss.Color("#d0d5e3"),
		base: lipgloss.Color("#e1e2e7"),
	}
)

// The current colors and styles, set by applyTheme. They change only in
// Update, when the terminal reports its background.
var (
	colorAccent, colorGreen, colorYellow, colorRed, colorMagenta, colorCyan color.Color
	colorGray, colorBorder, colorSelection, colorBase                       color.Color

	bold, faint, selected lipgloss.Style
)

func init() { applyTheme(true) }

func applyTheme(dark bool) {
	p := lightPalette
	if dark {
		p = darkPalette
	}
	colorAccent, colorGreen, colorYellow, colorRed, colorMagenta, colorCyan = p.accent, p.green, p.yellow, p.red, p.magenta, p.cyan
	colorGray, colorBorder, colorSelection, colorBase = p.muted, p.border, p.selection, p.base
	bold = lipgloss.NewStyle().Bold(true)
	faint = lipgloss.NewStyle().Foreground(colorGray)
	selected = lipgloss.NewStyle().Background(colorSelection).Bold(true)
}

// box draws a bordered box of exactly w×h cells with the title, and an
// optional right-hand title, in its top border. Lines are cut to fit.
func box(title, right string, lines []string, w, h int, focused bool) string {
	if w < 4 || h < 2 {
		return ""
	}
	border := lipgloss.NewStyle().Foreground(colorBorder)
	titleStyle := lipgloss.NewStyle().Foreground(colorGray).Bold(true)
	if focused {
		border = lipgloss.NewStyle().Foreground(colorAccent)
		titleStyle = lipgloss.NewStyle().Foreground(colorAccent).Bold(true)
	}
	inner := w - 2
	top := ""
	if title != "" {
		top = " " + ansi.Truncate(title, max(inner-4, 1), "…") + " "
	}
	rightW := 0
	if right != "" && lipgloss.Width(top)+lipgloss.Width(right)+4 <= inner {
		rightW = lipgloss.Width(right) + 2
	}
	fill := inner - 1 - lipgloss.Width(top) - rightW
	var b strings.Builder
	b.WriteString(border.Render("╭─"))
	b.WriteString(titleStyle.Render(top))
	b.WriteString(border.Render(strings.Repeat("─", max(fill, 0))))
	if rightW > 0 {
		b.WriteString(" " + right + " ")
	}
	b.WriteString(border.Render("╮"))
	side := border.Render("│")
	for i := range h - 2 {
		line := ""
		if i < len(lines) {
			line = ansi.Truncate(lines[i], inner, "…")
		}
		b.WriteString("\n" + side + line + strings.Repeat(" ", max(inner-lipgloss.Width(line), 0)) + side)
	}
	b.WriteString("\n" + border.Render("╰"+strings.Repeat("─", inner)+"╯"))
	return b.String()
}

// pane is a box with a title and no right-hand title.
func pane(title string, lines []string, w, h int, focused bool) string {
	return box(title, "", lines, w, h, focused)
}

// selectLine shows a selected row across the full width; in a pane
// without focus it is only bold.
func selectLine(s string, width int, focused bool) string {
	s = ansi.Truncate(s, width, "…")
	if !focused {
		return bold.Render(s)
	}
	return selected.Render(s + strings.Repeat(" ", max(width-lipgloss.Width(s), 0)))
}

// tabs renders a row of tabs with the active one highlighted.
func tabs(names []string, active int) string {
	var parts []string
	for i, n := range names {
		if i == active {
			parts = append(parts, lipgloss.NewStyle().Background(colorAccent).Foreground(colorBase).Bold(true).Render(" "+n+" "))
		} else {
			parts = append(parts, faint.Render(" "+n+" "))
		}
	}
	return strings.Join(parts, "")
}
