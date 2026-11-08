package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// graphStyle colors the characters of git's graph prefix.
type graphStyle struct {
	commitDot    lipgloss.Style
	verticalLine lipgloss.Style
	branchLine   lipgloss.Style
}

func defaultGraphStyle() graphStyle {
	return graphStyle{
		commitDot:    lipgloss.NewStyle().Foreground(lipgloss.Color("14")),
		verticalLine: lipgloss.NewStyle().Foreground(lipgloss.Color("8")),
		branchLine:   lipgloss.NewStyle().Foreground(lipgloss.Color("11")),
	}
}

// renderGraphPrefix colors one row's graph prefix, on the selection
// background when highlighted.
func renderGraphPrefix(prefix string, style graphStyle, highlight bool) string {
	plain := lipgloss.NewStyle()
	if highlight {
		plain = plain.Background(selectionBackground)
		style.commitDot = style.commitDot.Background(selectionBackground)
		style.verticalLine = style.verticalLine.Background(selectionBackground)
		style.branchLine = style.branchLine.Background(selectionBackground)
	}
	var b strings.Builder
	for _, ch := range prefix {
		switch ch {
		case '*':
			b.WriteString(style.commitDot.Render("*"))
		case '|':
			b.WriteString(style.verticalLine.Render("|"))
		case '/', '\\', '_':
			b.WriteString(style.branchLine.Render(string(ch)))
		default:
			b.WriteString(plain.Render(string(ch)))
		}
	}
	return b.String()
}
