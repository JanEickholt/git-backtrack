package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/Jan/git-backtrack/internal/gitops"
)

func (m Model) authorColumnWidth(folds foldDisplayIndex) int {
	width := 0
	for _, commit := range m.commits {
		width = max(width, len(authorIdentity(commit.AuthorName, commit.AuthorEmail, m.options.ShowEmail)))
	}
	for _, commit := range m.commits {
		if change := m.editMap[commit.Hash.String()]; change != nil {
			name := authorIdentity(commit.AuthorName, commit.AuthorEmail, m.options.ShowEmail)
			if change.Operation == gitops.ForgeDrop {
				name = "[drop] " + name
			} else if change.Operation == gitops.ForgeCombine {
				name = folds.ByHash[commit.Hash.String()].Label + name
			} else if change.NewAuthor != nil {
				name = authorIdentity(change.NewAuthor.Name, change.NewAuthor.Email, m.options.ShowEmail || change.NewAuthor.Email != "")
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

// renderCommitRow draws a commit in the aligned layout, with its queued
// change if it has one.
func renderCommitRow(commit gitops.CommitInfo, change *gitops.ForgeChange, fold foldDisplay, row rowLayout) string {
	if change == nil {
		return renderCommitLine(commit, row)
	}
	return renderChangedCommit(commit, change, fold, row)
}

// renderCommitLine draws a commit without a queued change in the aligned
// layout: short hash, author, date, line stats and subject.
func renderCommitLine(commit gitops.CommitInfo, row rowLayout) string {
	hashStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("14")).Bold(true), commit.IsUnpushed)
	authorStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("12")), commit.IsUnpushed)
	dateStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("8")), commit.IsUnpushed)
	addStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("10")), commit.IsUnpushed)
	delStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("9")), commit.IsUnpushed)
	msgStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("15")), commit.IsUnpushed)

	date := formatCommitTime(commit.AuthorDate, row.showTimezone)
	staticWidth := len(commit.ShortHash) + 2 + row.authorWidth + 2 + len(date) + 2
	if row.showLineDiffs {
		staticWidth += row.statWidth + 1 + row.statWidth + 2
	}
	msg := truncateForWidth(strings.SplitN(commit.Message, "\n", 2)[0], row.width-staticWidth-row.suffixWidth)

	sep := row.separator().Render("  ")
	author := formatAuthorColumn(authorIdentity(commit.AuthorName, commit.AuthorEmail, row.showEmail), row.authorWidth)
	line := hashStyle.Render(commit.ShortHash) + sep + authorStyle.Render(author) + sep + dateStyle.Render(date) + sep
	if row.showLineDiffs {
		line += addStyle.Render(formatStat("+", commit.Additions, commit.HasStats(), row.statWidth)) + row.separator().Render(" ") +
			delStyle.Render(formatStat("-", commit.Deletions, commit.HasStats(), row.statWidth)) + sep
	}
	line += msgStyle.Render(msg)
	return row.finish(line, staticWidth+len(msg)+row.suffixWidth)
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

func renderCommitSuffix(change *gitops.ForgeChange, hasTimeWarning bool, highlight bool) (string, int) {
	parts := make([]string, 0, 3)
	width := 0
	if hasTimeWarning {
		text := " ⚠️time"
		style := errorStyle
		if highlight {
			style = style.Background(selectionBackground)
		}
		parts = append(parts, style.Render(text))
		width += lipgloss.Width(text)
	}
	if change != nil && change.NewDate != nil {
		text := " [time]"
		style := editStyle
		if highlight {
			style = style.Background(selectionBackground)
		}
		parts = append(parts, style.Render(text))
		width += lipgloss.Width(text)
	}
	if change != nil && change.NewMessage != "" {
		text := " [msg]"
		style := editStyle
		if highlight {
			style = style.Background(selectionBackground)
		}
		parts = append(parts, style.Render(text))
		width += lipgloss.Width(text)
	}
	return strings.Join(parts, ""), width
}

func renderCleanCommit(original gitops.CommitInfo, change *gitops.ForgeChange, fold foldDisplay, row rowLayout) string {
	name := authorIdentity(original.AuthorName, original.AuthorEmail, row.showEmail)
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
				name = authorIdentity(change.NewAuthor.Name, change.NewAuthor.Email, row.showEmail || change.NewAuthor.Email != "")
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

	addStr := formatStat("+", original.Additions, original.HasStats(), 0)
	delStr := formatStat("-", original.Deletions, original.HasStats(), 0)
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
	name := formatAuthorColumn(tag+authorIdentity(original.AuthorName, original.AuthorEmail, row.showEmail), row.authorWidth)

	prefix := multilineMessagePrefix(fullMsg)
	prefixWidth := len(prefix)

	hashStyle := row.emphasize(lipgloss.NewStyle().Foreground(color).Bold(true), original.IsUnpushed)
	nameStyle := row.emphasize(lipgloss.NewStyle().Foreground(color).Bold(true), original.IsUnpushed)
	addStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("10")), original.IsUnpushed)
	delStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("9")), original.IsUnpushed)
	textStyle := row.emphasize(lipgloss.NewStyle().Foreground(lipgloss.Color("8")), original.IsUnpushed)

	addStr := formatStat("+", original.Additions, original.HasStats(), row.statWidth)
	delStr := formatStat("-", original.Deletions, original.HasStats(), row.statWidth)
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
	name := authorIdentity(original.AuthorName, original.AuthorEmail, row.showEmail)
	date := formatCommitTime(original.AuthorDate, row.showTimezone)
	fullMsg := original.Message
	msg := strings.Split(original.Message, "\n")[0]

	if change.NewAuthor != nil {
		name = authorIdentity(change.NewAuthor.Name, change.NewAuthor.Email, row.showEmail || change.NewAuthor.Email != "")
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
	namePart := nameStyle.Render(formatAuthorColumn(name, row.authorWidth))
	datePart := dateStyle.Render(date)
	addPart := addStyle.Render(formatStat("+", original.Additions, original.HasStats(), row.statWidth))
	delPart := delStyle.Render(formatStat("-", original.Deletions, original.HasStats(), row.statWidth))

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

// authorIdentity is the author as the overview shows it: the name, with the
// email when showEmail is set.
func authorIdentity(name string, email string, showEmail bool) string {
	if showEmail && email != "" {
		return name + " <" + email + ">"
	}
	return name
}

// formatAuthorColumn fits an author into its column of width characters.
func formatAuthorColumn(author string, width int) string {
	author = truncateForWidth(author, width)
	return author + strings.Repeat(" ", width-len(author))
}

// formatStat right-aligns a +N/-N line count in width characters; counts
// still loading show as "+?".
func formatStat(sign string, value int, loaded bool, width int) string {
	text := sign + "?"
	if loaded {
		text = fmt.Sprintf("%s%d", sign, value)
	}
	return fmt.Sprintf("%*s", width, text)
}

// statColumnWidth is the width of the widest line count among commits.
func statColumnWidth(commits []gitops.CommitInfo) int {
	width := 0
	for _, commit := range commits {
		width = max(width, len(formatStat("+", commit.Additions, commit.HasStats(), 0)), len(formatStat("-", commit.Deletions, commit.HasStats(), 0)))
	}
	return width
}

// rowStart draws the cursor and the selection marker in front of a row.
func rowStart(highlight, selected bool) string {
	marker := "    "
	if selected {
		marker = "[x] "
	}
	if !highlight {
		if selected {
			marker = editStyle.Render(marker)
		}
		return "  " + marker
	}
	background := lipgloss.NewStyle().Background(selectionBackground)
	markerStyle := background
	if selected {
		markerStyle = editStyle.Background(selectionBackground)
	}
	return background.Render("> ") + markerStyle.Render(marker)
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
