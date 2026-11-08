package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/Jan/git-backtrack/internal/gitops"
)

func (m Model) authorColumnWidth(folds foldDisplayIndex) int {
	width := gitops.AuthorColumnWidthWithEmail(m.commits, m.options.ShowEmail)
	for _, commit := range m.commits {
		if change := m.editMap[commit.Hash.String()]; change != nil {
			name := gitops.FormatCommitAuthorIdentity(commit.AuthorName, commit.AuthorEmail, m.options.ShowEmail)
			if change.Operation == gitops.ForgeDrop {
				name = "[drop] " + name
			} else if change.Operation == gitops.ForgeCombine {
				name = folds.ByHash[commit.Hash.String()].Label + name
			} else if change.NewAuthor != nil {
				name = gitops.FormatCommitAuthorIdentity(change.NewAuthor.Name, change.NewAuthor.Email, m.options.ShowEmail || change.NewAuthor.Email != "")
			}
			if len(name) > width {
				width = len(name)
			}
		}
	}
	return width
}

// selectionBackground marks the row under the cursor.
var selectionBackground = lipgloss.Color("237")

// rowLayout is what drawing a commit row needs besides the commit itself.
type rowLayout struct {
	width     int
	highlight bool
	// suffix holds the change markers drawn after the message; suffixWidth
	// is its printable width.
	suffix        string
	suffixWidth   int
	authorWidth   int
	statWidth     int
	showTimezone  bool
	showEmail     bool
	showLineDiffs bool
}

// emphasize bolds a style for unpushed commits and gives it the selection
// background on the highlighted row.
func (row rowLayout) emphasize(style lipgloss.Style, unpushed bool) lipgloss.Style {
	if unpushed {
		style = style.Bold(true)
	}
	if row.highlight {
		style = style.Background(selectionBackground)
	}
	return style
}

// separator is the style of the spaces between columns.
func (row rowLayout) separator() lipgloss.Style {
	if row.highlight {
		return lipgloss.NewStyle().Background(selectionBackground)
	}
	return lipgloss.NewStyle()
}

// finish appends the suffix and pads the highlighted row to the full width,
// so the selection background spans it; lineLen is the printable length so
// far plus the suffix.
func (row rowLayout) finish(line string, lineLen int) string {
	line += row.suffix
	if row.highlight && row.width > lineLen {
		line += row.separator().Render(strings.Repeat(" ", row.width-lineLen))
	}
	return line
}

// foldTag returns the label and color a fold member is drawn with.
func foldTag(fold foldDisplay) (string, lipgloss.Color) {
	label, color := fold.Label, fold.Color
	if label == "" {
		label = "[fold] "
	}
	if color == "" {
		color = "11"
	}
	return label, lipgloss.Color(color)
}

// renderChangedCommit draws a commit with a queued change in the aligned
// layout: dropped, folded or edited.
func renderChangedCommit(original gitops.CommitInfo, change *gitops.ForgeChange, fold foldDisplay, row rowLayout) string {
	switch change.Operation {
	case gitops.ForgeDrop:
		return renderTaggedCommit(original, "[drop] ", lipgloss.Color("9"), row)
	case gitops.ForgeCombine:
		label, color := foldTag(fold)
		return renderTaggedCommit(original, label, color, row)
	default:
		return renderModifiedCommit(original, change, row)
	}
}

func renderCommitSuffix(change *gitops.ForgeChange, hasTimeWarning bool, highlight bool, bg lipgloss.Color) (string, int) {
	parts := make([]string, 0, 3)
	width := 0
	if hasTimeWarning {
		text := " ⚠️time"
		style := errorStyle
		if highlight {
			style = style.Background(bg)
		}
		parts = append(parts, style.Render(text))
		width += lipgloss.Width(text)
	}
	if change != nil && change.NewDate != nil {
		text := " [time]"
		style := editStyle
		if highlight {
			style = style.Background(bg)
		}
		parts = append(parts, style.Render(text))
		width += lipgloss.Width(text)
	}
	if change != nil && change.NewMessage != "" {
		text := " [msg]"
		style := editStyle
		if highlight {
			style = style.Background(bg)
		}
		parts = append(parts, style.Render(text))
		width += lipgloss.Width(text)
	}
	return strings.Join(parts, ""), width
}

func renderCleanCommit(original gitops.CommitInfo, change *gitops.ForgeChange, fold foldDisplay, row rowLayout) string {
	name := gitops.FormatCommitAuthorIdentity(original.AuthorName, original.AuthorEmail, row.showEmail)
	date := formatCommitTime(original.AuthorDate, row.showTimezone)
	fullMsg := original.Message
	msg := strings.Split(original.Message, "\n")[0]
	hashColor := lipgloss.Color("14")
	nameColor := lipgloss.Color("12")

	if change != nil {
		switch change.Operation {
		case gitops.ForgeDrop:
			name = "[drop] " + name
			hashColor = lipgloss.Color("9")
			nameColor = lipgloss.Color("9")
		case gitops.ForgeCombine:
			label, color := foldTag(fold)
			name = label + name
			hashColor = color
			nameColor = color
		default:
			if change.NewAuthor != nil {
				name = gitops.FormatCommitAuthorIdentity(change.NewAuthor.Name, change.NewAuthor.Email, row.showEmail || change.NewAuthor.Email != "")
			}
			if change.NewDate != nil {
				date = formatCommitTime(*change.NewDate, row.showTimezone)
			}
			if change.NewMessage != "" {
				msg = strings.Split(change.NewMessage, "\n")[0]
				fullMsg = change.NewMessage
			}
		}
	}

	prefix := multilineMessagePrefix(fullMsg)
	prefixWidth := len(prefix)

	hashStyle := row.emphasize(lipgloss.NewStyle().Foreground(hashColor).Bold(true), original.IsUnpushed)
	nameStyle := row.emphasize(lipgloss.NewStyle().Foreground(nameColor), original.IsUnpushed)
	dateStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("8")), original.IsUnpushed)
	addStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("10")), original.IsUnpushed)
	delStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("9")), original.IsUnpushed)
	msgStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("15")), original.IsUnpushed)

	addStr := gitops.FormatCommitStatInfo("+", original.Additions, original.HasStats(), 0)
	delStr := gitops.FormatCommitStatInfo("-", original.Deletions, original.HasStats(), 0)
	staticWidth := len(original.ShortHash) + 1 + len(name) + 1 + len(date) + 1
	if row.showLineDiffs {
		statsWidth := len(addStr) + 1 + len(delStr)
		staticWidth += statsWidth + 1
	}
	msg = truncateForWidth(msg, row.width-staticWidth-row.suffixWidth-prefixWidth)

	sep := row.separator().Render(" ")
	line := hashStyle.Render(original.ShortHash) + sep +
		nameStyle.Render(name) + sep +
		dateStyle.Render(date) + sep
	if row.showLineDiffs {
		line += addStyle.Render(addStr) + sep + delStyle.Render(delStr) + sep
	}
	if prefix != "" {
		line += statusStyle.Render(prefix)
	}
	line += msgStyle.Render(msg)
	return row.finish(line, staticWidth+prefixWidth+len(msg)+row.suffixWidth)
}

func renderTaggedCommit(original gitops.CommitInfo, tag string, color lipgloss.Color, row rowLayout) string {
	fullMsg := original.Message
	msg := strings.Split(original.Message, "\n")[0]
	date := formatCommitTime(original.AuthorDate, row.showTimezone)
	name := gitops.FormatCommitAuthor(tag+gitops.FormatCommitAuthorIdentity(original.AuthorName, original.AuthorEmail, row.showEmail), row.authorWidth)

	prefix := multilineMessagePrefix(fullMsg)
	prefixWidth := len(prefix)

	hashStyle := row.emphasize(lipgloss.NewStyle().Foreground(color).Bold(true), original.IsUnpushed)
	nameStyle := row.emphasize(lipgloss.NewStyle().Foreground(color).Bold(true), original.IsUnpushed)
	addStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("10")), original.IsUnpushed)
	delStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("9")), original.IsUnpushed)
	textStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("8")), original.IsUnpushed)

	addStr := gitops.FormatCommitStatInfo("+", original.Additions, original.HasStats(), row.statWidth)
	delStr := gitops.FormatCommitStatInfo("-", original.Deletions, original.HasStats(), row.statWidth)
	staticWidth := len(original.ShortHash) + 2 + row.authorWidth + 2 + len(date) + 2
	if row.showLineDiffs {
		staticWidth += row.statWidth + 1 + row.statWidth + 2
	}
	msg = truncateForWidth(msg, row.width-staticWidth-row.suffixWidth-prefixWidth)

	sep := row.separator().Render("  ")
	statSep := row.separator().Render(" ")
	line := hashStyle.Render(original.ShortHash) + sep + nameStyle.Render(name) + sep + textStyle.Render(date) + sep
	if row.showLineDiffs {
		line += addStyle.Render(addStr) + statSep + delStyle.Render(delStr) + sep
	}
	if prefix != "" {
		line += statusStyle.Render(prefix)
	}
	line += textStyle.Render(msg)
	return row.finish(line, staticWidth+prefixWidth+len(msg)+row.suffixWidth)
}

func renderModifiedCommit(original gitops.CommitInfo, change *gitops.ForgeChange, row rowLayout) string {
	name := gitops.FormatCommitAuthorIdentity(original.AuthorName, original.AuthorEmail, row.showEmail)
	date := formatCommitTime(original.AuthorDate, row.showTimezone)
	fullMsg := original.Message
	msg := strings.Split(original.Message, "\n")[0]

	if change.NewAuthor != nil {
		name = gitops.FormatCommitAuthorIdentity(change.NewAuthor.Name, change.NewAuthor.Email, row.showEmail || change.NewAuthor.Email != "")
	}
	if change.NewDate != nil {
		date = formatCommitTime(*change.NewDate, row.showTimezone)
	}
	if change.NewMessage != "" {
		msg = strings.Split(change.NewMessage, "\n")[0]
		fullMsg = change.NewMessage
	}

	prefix := multilineMessagePrefix(fullMsg)
	prefixWidth := len(prefix)

	hashStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("14")).Bold(true), original.IsUnpushed)
	nameStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("11")), original.IsUnpushed)
	dateStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("10")), original.IsUnpushed)
	addStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("10")), original.IsUnpushed)
	delStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("9")), original.IsUnpushed)
	msgStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("15")), original.IsUnpushed)

	hashPart := hashStyle.Render(original.ShortHash)
	namePart := nameStyle.Render(gitops.FormatCommitAuthor(name, row.authorWidth))
	datePart := dateStyle.Render(date)
	addPart := addStyle.Render(gitops.FormatCommitStatInfo("+", original.Additions, original.HasStats(), row.statWidth))
	delPart := delStyle.Render(gitops.FormatCommitStatInfo("-", original.Deletions, original.HasStats(), row.statWidth))

	staticWidth := len(original.ShortHash) + 2 + row.authorWidth + 2 + len(date) + 2
	if row.showLineDiffs {
		staticWidth += row.statWidth + 1 + row.statWidth + 2
	}
	msg = truncateForWidth(msg, row.width-staticWidth-row.suffixWidth-prefixWidth)

	sep := row.separator().Render("  ")
	statSep := row.separator().Render(" ")
	line := hashPart + sep + namePart + sep + datePart + sep
	if row.showLineDiffs {
		line += addPart + statSep + delPart + sep
	}
	if prefix != "" {
		line += statusStyle.Render(prefix)
	}
	line += msgStyle.Render(msg)
	return row.finish(line, staticWidth+prefixWidth+len(msg)+row.suffixWidth)
}

func truncateForWidth(value string, width int) string {
	if width <= 0 {
		return ""
	}
	if len(value) <= width {
		return value
	}
	if width <= 3 {
		return value[:width]
	}
	return value[:width-3] + "..."
}

func multilineMessagePrefix(msg string) string {
	if !strings.Contains(msg, "\n") {
		return ""
	}
	lines := strings.Count(msg, "\n") + 1
	return fmt.Sprintf("[%d] ", lines)
}
