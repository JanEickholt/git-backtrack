package tui

import (
	"fmt"
	"io"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/list"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Jan/git-backtrack/internal/gitops"
)

func (m Model) handleListKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.Quit):
		return m, tea.Quit

	case key.Matches(msg, m.keys.PageUp):
		m.moveListPage(-1)
		return m, nil

	case key.Matches(msg, m.keys.PageDown):
		m.moveListPage(1)
		return m, nil

	case key.Matches(msg, m.keys.Parent):
		m.jumpToParent()
		return m, nil

	case key.Matches(msg, m.keys.Edit):
		if len(m.commits) == 0 {
			return m, nil
		}
		idx := m.list.Index()
		if idx >= 0 && idx < len(m.commits) {
			m.editingCommit = &m.commits[idx]
			m.initEditFields()
			m.editErr = ""
			m.state = ViewEdit
		}
		return m, nil

	case key.Matches(msg, m.keys.Select):
		if len(m.commits) == 0 {
			return m, nil
		}
		idx := m.list.Index()
		if idx >= 0 && idx < len(m.commits) {
			hash := m.commits[idx].Hash.String()
			m.selectedCommits[hash] = !m.selectedCommits[hash]
		}
		return m, nil

	case key.Matches(msg, m.keys.Undo):
		m.undoLastChange()
		return m, nil

	case key.Matches(msg, m.keys.Drop):
		if len(m.commits) == 0 {
			return m, nil
		}
		selectedCommits := m.selectedCommitInfos()
		if len(selectedCommits) > 0 {
			m.applyWithUndo(func() {
				m.toggleDropForCommits(selectedCommits)
			})
			return m, nil
		}
		idx := m.list.Index()
		if idx >= 0 && idx < len(m.commits) {
			m.applyWithUndo(func() {
				m.toggleDropForCommits([]gitops.CommitInfo{m.commits[idx]})
			})
		}
		return m, nil

	case key.Matches(msg, m.keys.Combine):
		selectedCommits := m.selectedCommitInfos()
		if len(selectedCommits) < 2 {
			return m, nil
		}
		idx := m.list.Index()
		if idx < 0 || idx >= len(m.commits) || !m.selectedCommits[m.commits[idx].Hash.String()] {
			return m, nil
		}
		m.applyWithUndo(func() {
			m.toggleCombineForCommits(selectedCommits, m.commits[idx].Hash)
		})
		return m, nil

	case key.Matches(msg, m.keys.BatchEdit):
		selectedCount := 0
		for _, v := range m.selectedCommits {
			if v {
				selectedCount++
			}
		}
		if selectedCount == 0 {
			return m, nil
		}
		m.initBatchFields()
		m.state = ViewBatchEdit
		return m, nil

	case key.Matches(msg, m.keys.TimingFix):
		if len(m.commits) == 0 {
			return m, nil
		}
		idx := m.list.Index()
		if idx < 0 || idx >= len(m.commits) || !hasTimeAnomaly(m.commits[idx], m.commits, m.editMap) {
			return m, nil
		}
		selected := descendantSelection(m.commits, m.commits[idx].Hash.String())
		adjustment := minimumTimingFixAdjustment(m.commits, selected, m.editMap)
		adjustmentText := formatPositiveTimeAdjustment(adjustment)
		if adjustmentText == "" {
			return m, nil
		}
		m.selectedCommits = selected
		m.initBatchFields()
		m.batchFields[m.batchFocus].Blur()
		m.batchFocus = 2
		m.batchFields[m.batchFocus].SetValue(adjustmentText)
		m.batchFields[m.batchFocus].Focus()
		m.state = ViewBatchEdit
		return m, nil

	case key.Matches(msg, m.keys.Reset):
		if len(m.commits) == 0 {
			return m, nil
		}
		idx := m.list.Index()
		if idx >= 0 && idx < len(m.commits) {
			hash := m.commits[idx].Hash.String()
			m.applyWithUndo(func() {
				m.dissolveFolds([]string{hash})
				m.removeChange(hash)
			})
		}
		return m, nil

	case key.Matches(msg, m.keys.Shorten):
		if len(m.commits) == 0 {
			return m, nil
		}
		selectedCommits := m.selectedCommitInfos()
		if len(selectedCommits) > 0 {
			m.applyWithUndo(func() {
				m.shortenMessageForCommits(selectedCommits)
			})
			return m, nil
		}
		idx := m.list.Index()
		if idx >= 0 && idx < len(m.commits) {
			m.applyWithUndo(func() {
				m.shortenMessageForCommits([]gitops.CommitInfo{m.commits[idx]})
			})
		}
		return m, nil

	case key.Matches(msg, m.keys.Refresh):
		return m, m.refresh()

	case key.Matches(msg, m.keys.Apply):
		if len(m.editQueue) == 0 {
			return m, nil
		}
		// Replay everything up front so conflicts and refused changes show
		// on the confirm screen instead of after confirming.
		m.plan, m.planErr = gitops.NewHistoryRewriter(m.repo).Plan(m.editQueue)
		m.state = ViewConfirm
		return m, nil

	case key.Matches(msg, m.keys.SwitchBranch):
		m.state = ViewBranch
		return m, nil

	case key.Matches(msg, m.keys.Settings):
		m.state = ViewSettings
		return m, nil

	case msg.String() == "R":
		return m.openBackupRestore()
	}

	var cmd tea.Cmd
	m.list, cmd = m.list.Update(msg)
	m.updateListScrollOffset(m.visibleListRows())
	return m, cmd
}

func (m *Model) moveListPage(direction int) {
	if len(m.commits) == 0 || direction == 0 {
		return
	}
	maxRows := m.visibleListRows()
	selectedIndex := m.list.Index()
	targetIndex := pageMoveTargetIndex(len(m.commits), selectedIndex, maxRows, direction)
	if !m.options.disablesGraph() && m.graph != nil {
		targetIndex = pageMoveTargetCommit(m.graph, len(m.commits), selectedIndex, maxRows, direction)
	}
	m.list.Select(targetIndex)
	m.updateListScrollOffset(maxRows)
}

func (m *Model) jumpToParent() {
	idx := m.list.Index()
	if idx < 0 || idx >= len(m.commits) {
		return
	}
	for _, parent := range m.commits[idx].Parents {
		for parentIndex, commit := range m.commits {
			if commit.Hash == parent {
				m.list.Select(parentIndex)
				m.updateListScrollOffset(m.visibleListRows())
				return
			}
		}
	}
}

func (m *Model) updateListScrollOffset(maxRows int) {
	selectedIndex := m.list.Index()
	if m.options.disablesGraph() {
		m.scrollOffset = scrollOffsetForSelectedIndex(len(m.commits), selectedIndex, m.scrollOffset, maxRows)
		return
	}
	if m.graph == nil {
		return
	}
	m.scrollOffset = scrollOffsetForSelectedCommit(m.graph, selectedIndex, m.scrollOffset, maxRows)
}

func (m Model) visibleListRows() int {
	maxRows := m.height - 2
	if maxRows <= 0 {
		maxRows = 20
	}
	return maxRows
}

func (m Model) handleBranchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.Quit), key.Matches(msg, m.keys.Cancel):
		m.state = ViewList
		return m, nil

	case key.Matches(msg, m.keys.Confirm):
		idx := m.branchList.Index()
		if idx >= 0 && idx < len(m.branchList.Items()) {
			item := m.branchList.Items()[idx]
			if bi, ok := item.(branchItem); ok {
				err := m.repo.SwitchBranch(bi.name)
				if err != nil {
					m.err = err
					m.state = ViewList
					return m, nil
				}
				m.currentBranch = bi.name
				m.editQueue = make([]gitops.ForgeChange, 0)
				m.editMap = make(map[string]*gitops.ForgeChange)
				m.undoStack = nil
				m.selectedCommits = make(map[string]bool)
				cmd := m.refresh()
				m.state = ViewList
				return m, cmd
			}
		}
		m.state = ViewList
		return m, nil
	}

	var cmd tea.Cmd
	m.branchList, cmd = m.branchList.Update(msg)
	return m, cmd
}

func (m Model) renderListView() string {
	var b strings.Builder
	if m.err != nil {
		return errorStyle.Render(fmt.Sprintf("Error: %v", m.err))
	}
	if len(m.commits) == 0 {
		return statusStyle.Render("No commits found in repository")
	}
	if !m.options.disablesGraph() && (m.graph == nil || len(m.graph.Rows) == 0) {
		return statusStyle.Render("Loading...")
	}
	selectedCount := 0
	for _, v := range m.selectedCommits {
		if v {
			selectedCount++
		}
	}

	var headerParts []string
	headerParts = append(headerParts, "git-backtrack")
	if m.currentBranch != "" {
		headerParts = append(headerParts, m.currentBranch)
	}
	headerParts = append(headerParts, fmt.Sprintf("%d commits", len(m.commits)))
	if selectedCount > 0 {
		headerParts = append(headerParts, fmt.Sprintf("%d selected", selectedCount))
	}
	if len(m.editQueue) > 0 {
		headerParts = append(headerParts, fmt.Sprintf("%d pending", len(m.editQueue)))
	}

	b.WriteString(titleStyle.Render(strings.Join(headerParts, " | ")))
	b.WriteString("\n")
	if m.revertStatus != "" {
		b.WriteString(statusStyle.Render(m.revertStatus))
		b.WriteString("\n")
	}
	maxRows := m.height - 2
	if maxRows <= 0 {
		maxRows = 20
	}
	if m.options.CleanView {
		m.renderCleanRows(&b, maxRows, selectedCount)
		return b.String()
	}
	if m.options.PlainView {
		m.renderPlainRows(&b, maxRows, selectedCount)
		return b.String()
	}

	bg := lipgloss.Color("237")
	bgStyle := lipgloss.NewStyle().Background(bg)
	style := gitops.DefaultGraphStyle()
	folds := m.foldDisplayIndex()
	authorWidth := m.authorColumnWidth(folds)
	statWidth := gitops.StatColumnWidth(m.commits)

	visualLinesRendered := 0
	rowIndex := m.scrollOffset
	for rowIndex < len(m.graph.Rows) && visualLinesRendered < maxRows {
		row := m.graph.Rows[rowIndex]
		lineWidth := m.width - 6

		if !row.IsCommit || row.CommitIndex < 0 || row.CommitIndex >= len(m.commits) {
			line := gitops.RenderGraphLineWithColumnWidths(m.graph, m.commits, rowIndex, lineWidth, style, false, "", 0, authorWidth, statWidth)
			b.WriteString("      ")
			b.WriteString(line)
			b.WriteString("\n")
			visualLinesRendered++
			rowIndex++
			continue
		}

		commitIndex := row.CommitIndex
		commit := m.commits[commitIndex]
		highlight := commitIndex == m.list.Index()
		hasWarning := hasTimeAnomaly(commit, m.commits, m.editMap)
		change := m.editMap[commit.Hash.String()]
		suffix, suffixWidth := renderCommitSuffix(change, hasWarning, highlight, bg)
		showLineDiffs := m.options.showsLineDiffs()

		line := gitops.RenderGraphLineWithColumnWidthsAndOptions(m.graph, m.commits, rowIndex, lineWidth, style, highlight, suffix, suffixWidth, authorWidth, statWidth, m.options.ShowTimezone, m.options.ShowEmail, showLineDiffs)
		if change != nil {
			prefixText := truncateForWidth(row.Prefix, lineWidth)
			prefix := gitops.RenderGraphPrefix(prefixText, style, highlight)
			commitWidth := lineWidth - len(prefixText)
			if commitWidth < 0 {
				commitWidth = 0
			}
			layout := rowLayout{width: commitWidth, highlight: highlight, suffix: suffix, suffixWidth: suffixWidth, authorWidth: authorWidth, statWidth: statWidth, showTimezone: m.options.ShowTimezone, showEmail: m.options.ShowEmail, showLineDiffs: showLineDiffs}
			line = prefix + renderChangedCommit(commit, change, folds.ByHash[commit.Hash.String()], layout)
		}

		selected := m.selectedCommits[commit.Hash.String()]
		var selMarker string
		if selected {
			if highlight {
				selMarker = editStyle.Background(bg).Render("[x] ")
			} else {
				selMarker = editStyle.Render("[x] ")
			}
		} else {
			if highlight {
				selMarker = bgStyle.Render("    ")
			} else {
				selMarker = "    "
			}
		}

		var fullLine string
		if highlight {
			fullLine = bgStyle.Render("> ") + selMarker + line
		} else {
			fullLine = "  " + selMarker + line
		}

		b.WriteString(fullLine)
		b.WriteString("\n")
		visualLinesRendered++
		rowIndex++
	}

	b.WriteString(m.renderListFooter(selectedCount))
	return b.String()
}

func (m Model) renderCleanRows(b *strings.Builder, maxRows int, selectedCount int) {
	bg := lipgloss.Color("237")
	bgStyle := lipgloss.NewStyle().Background(bg)
	folds := m.foldDisplayIndex()

	start := scrollOffsetForSelectedIndex(len(m.commits), m.list.Index(), m.scrollOffset, maxRows)
	if start < 0 {
		start = 0
	}
	lineWidth := m.width - 6
	if lineWidth <= 0 {
		lineWidth = 80
	}

	visualLinesRendered := 0
	for commitIndex := start; commitIndex < len(m.commits) && visualLinesRendered < maxRows; commitIndex++ {
		commit := m.commits[commitIndex]
		highlight := commitIndex == m.list.Index()
		hasWarning := hasTimeAnomaly(commit, m.commits, m.editMap)
		change := m.editMap[commit.Hash.String()]
		suffix, suffixWidth := renderCommitSuffix(change, hasWarning, highlight, bg)
		layout := rowLayout{width: lineWidth, highlight: highlight, suffix: suffix, suffixWidth: suffixWidth, showTimezone: m.options.ShowTimezone, showEmail: m.options.ShowEmail, showLineDiffs: m.options.showsLineDiffs()}
		line := renderCleanCommit(commit, change, folds.ByHash[commit.Hash.String()], layout)
		selected := m.selectedCommits[commit.Hash.String()]
		var selMarker string
		if selected {
			if highlight {
				selMarker = editStyle.Background(bg).Render("[x] ")
			} else {
				selMarker = editStyle.Render("[x] ")
			}
		} else if highlight {
			selMarker = bgStyle.Render("    ")
		} else {
			selMarker = "    "
		}

		if highlight {
			b.WriteString(bgStyle.Render("> "))
		} else {
			b.WriteString("  ")
		}
		b.WriteString(selMarker)
		b.WriteString(line)
		b.WriteString("\n")
		visualLinesRendered++
	}

	b.WriteString(m.renderListFooter(selectedCount))
}

func (m Model) renderPlainRows(b *strings.Builder, maxRows int, selectedCount int) {
	bg := lipgloss.Color("237")
	bgStyle := lipgloss.NewStyle().Background(bg)
	folds := m.foldDisplayIndex()
	authorWidth := m.authorColumnWidth(folds)
	statWidth := gitops.StatColumnWidth(m.commits)

	start := scrollOffsetForSelectedIndex(len(m.commits), m.list.Index(), m.scrollOffset, maxRows)
	if start < 0 {
		start = 0
	}
	lineWidth := m.width - 6
	if lineWidth <= 0 {
		lineWidth = 80
	}

	visualLinesRendered := 0
	for commitIndex := start; commitIndex < len(m.commits) && visualLinesRendered < maxRows; commitIndex++ {
		commit := m.commits[commitIndex]
		highlight := commitIndex == m.list.Index()
		hasWarning := hasTimeAnomaly(commit, m.commits, m.editMap)
		change := m.editMap[commit.Hash.String()]
		suffix, suffixWidth := renderCommitSuffix(change, hasWarning, highlight, bg)
		showLineDiffs := m.options.showsLineDiffs()
		line := gitops.RenderCommitLineWithColumnWidthsAndOptions(commit, lineWidth, highlight, suffix, suffixWidth, authorWidth, statWidth, m.options.ShowTimezone, m.options.ShowEmail, showLineDiffs)
		if change != nil {
			layout := rowLayout{width: lineWidth, highlight: highlight, suffix: suffix, suffixWidth: suffixWidth, authorWidth: authorWidth, statWidth: statWidth, showTimezone: m.options.ShowTimezone, showEmail: m.options.ShowEmail, showLineDiffs: showLineDiffs}
			line = renderChangedCommit(commit, change, folds.ByHash[commit.Hash.String()], layout)
		}

		selected := m.selectedCommits[commit.Hash.String()]
		var selMarker string
		if selected {
			if highlight {
				selMarker = editStyle.Background(bg).Render("[x] ")
			} else {
				selMarker = editStyle.Render("[x] ")
			}
		} else if highlight {
			selMarker = bgStyle.Render("    ")
		} else {
			selMarker = "    "
		}

		if highlight {
			b.WriteString(bgStyle.Render("> "))
		} else {
			b.WriteString("  ")
		}
		b.WriteString(selMarker)
		b.WriteString(line)
		b.WriteString("\n")
		visualLinesRendered++
	}

	b.WriteString(m.renderListFooter(selectedCount))
}

type footerAction struct {
	key   string
	label string
}

func (m Model) renderListFooter(selectedCount int) string {
	actions := []footerAction{}
	if selectedCount > 0 {
		actions = append(actions,
			footerAction{key: "d", label: "drop"},
			footerAction{key: "f", label: "fold"},
			footerAction{key: "space", label: "select"},
			footerAction{key: "b", label: "batch"},
		)
	} else {
		actions = append(actions,
			footerAction{key: "e", label: "edit"},
			footerAction{key: "p", label: "parent"},
			footerAction{key: "d", label: "drop"},
			footerAction{key: "space", label: "select"},
			footerAction{key: "b", label: "batch"},
		)
	}
	if idx := m.list.Index(); idx >= 0 && idx < len(m.commits) && hasTimeAnomaly(m.commits[idx], m.commits, m.editMap) {
		actions = append(actions, footerAction{key: "T", label: "fix time"})
	}
	actions = append(actions, footerAction{key: "X", label: "shorten"})
	if idx := m.list.Index(); idx >= 0 && idx < len(m.commits) && m.editMap[m.commits[idx].Hash.String()] != nil {
		actions = append(actions, footerAction{key: "c", label: "clear"})
	}
	if len(m.undoStack) > 0 {
		actions = append(actions, footerAction{key: "u", label: "undo"})
	}
	actions = append(actions,
		footerAction{key: "B", label: "switch"},
		footerAction{key: "s", label: "settings"},
		footerAction{key: "r", label: "refresh"},
		footerAction{key: "R", label: "restore"},
		footerAction{key: "a", label: "apply"},
		footerAction{key: "q", label: "quit"},
	)
	return renderFooter(actions, m.width)
}

func renderFooter(actions []footerAction, width int) string {
	if len(actions) == 0 {
		return ""
	}
	parts := make([]string, 0, len(actions))
	for _, action := range actions {
		part := footerKeyStyle.Render(action.key)
		if action.label != "" {
			part += " " + footerTextStyle.Render(action.label)
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, footerTextStyle.Render("  "))
}

func (m Model) renderBranchView() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render("Switch Branch"))
	b.WriteString("\n\n")
	b.WriteString(m.branchList.View())
	b.WriteString("\n")
	b.WriteString(renderFooter([]footerAction{
		{key: "enter", label: "select"},
		{key: "esc", label: "cancel"},
	}, m.width))
	return b.String()
}

type commitItem struct {
	commit gitops.CommitInfo
}

func (i commitItem) FilterValue() string {
	return i.commit.Message
}

type commitDelegate struct{}

func (d commitDelegate) Height() int { return 1 }

func (d commitDelegate) Spacing() int { return 0 }

func (d commitDelegate) Update(_ tea.Msg, _ *list.Model) tea.Cmd { return nil }

func (d commitDelegate) Render(w io.Writer, m list.Model, index int, item list.Item) {
	i, ok := item.(commitItem)
	if !ok {
		return
	}

	line := fmt.Sprintf("%s  %s  %s  %s %s  %s",
		i.commit.ShortHash,
		i.commit.AuthorName,
		formatCommitTime(i.commit.AuthorDate, false),
		gitops.FormatCommitStatInfo("+", i.commit.Additions, i.commit.HasStats(), 0),
		gitops.FormatCommitStatInfo("-", i.commit.Deletions, i.commit.HasStats(), 0),
		strings.Split(i.commit.Message, "\n")[0],
	)

	if index%2 == 0 {
		line = lipgloss.NewStyle().Background(lipgloss.Color("235")).Render(line)
	}

	fmt.Fprintln(w, line)
}

type branchItem struct {
	name string
}

func (i branchItem) FilterValue() string { return i.name }

type branchDelegate struct{}

func (d branchDelegate) Height() int { return 1 }

func (d branchDelegate) Spacing() int { return 0 }

func (d branchDelegate) Update(_ tea.Msg, _ *list.Model) tea.Cmd { return nil }

func (d branchDelegate) Render(w io.Writer, m list.Model, index int, item list.Item) {
	i, ok := item.(branchItem)
	if !ok {
		return
	}

	prefix := "  "
	if index == m.Index() {
		prefix = "> "
	}

	line := prefix + i.name
	if index == m.Index() {
		line = selectedStyle.Render(line)
	} else {
		line = statusStyle.Render(line)
	}

	fmt.Fprintln(w, line)
}
