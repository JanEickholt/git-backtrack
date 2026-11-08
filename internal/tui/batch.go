package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/Jan/git-backtrack/internal/gitops"
)

func (m *Model) initBatchFields() {
	m.batchFields = make([]textinput.Model, 6)

	m.batchFields[0] = textinput.New()
	m.batchFields[0].Placeholder = "Author name (empty = keep original)"
	m.batchFields[0].SetValue("")
	m.batchFields[0].Width = 40
	m.batchFields[0].Focus()

	m.batchFields[1] = textinput.New()
	m.batchFields[1].Placeholder = "Author email (empty = keep original)"
	m.batchFields[1].SetValue("")
	m.batchFields[1].Width = 40

	m.batchFields[2] = textinput.New()
	m.batchFields[2].Placeholder = "Time adjust: -2h, +1d, -30m (empty = keep)"
	m.batchFields[2].SetValue("")
	m.batchFields[2].Width = 40

	m.batchFields[3] = textinput.New()
	m.batchFields[3].Placeholder = "Message (empty = keep original)"
	m.batchFields[3].SetValue("")
	m.batchFields[3].Width = 60

	m.batchFields[4] = textinput.New()
	m.batchFields[4].Placeholder = "Time spread: +1h, -30m (weighted distribution)"
	m.batchFields[4].SetValue("")
	m.batchFields[4].Width = 40

	m.batchFields[5] = textinput.New()
	m.batchFields[5].Placeholder = "Smart adjust: +10h (weighted by commit size/type)"
	m.batchFields[5].SetValue("")
	m.batchFields[5].Width = 40

	m.batchFocus = 0
	m.completeIdx = noCompletionIndex
}

func (m Model) handleBatchEditKey(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		switch {
		case key.Matches(msg, m.keys.Cancel):
			m.state = ViewList
			return m, nil

		case key.Matches(msg, m.keys.Confirm):
			if _, ok := batchCompletionKind(m.batchFocus); ok {
				if m.acceptBatchCompletion(true) {
					return m, nil
				}
			}
			return m.applyBatchChanges()

		case key.Matches(msg, m.keys.Tab), key.Matches(msg, m.keys.ShiftEnter):
			m.batchFields[m.batchFocus].Blur()
			m.batchFocus = (m.batchFocus + 1) % len(m.batchFields)
			m.completeIdx = noCompletionIndex
			m.batchFields[m.batchFocus].Focus()
			return m, nil

		case key.Matches(msg, m.keys.ShiftTab):
			m.batchFields[m.batchFocus].Blur()
			m.batchFocus = (m.batchFocus + len(m.batchFields) - 1) % len(m.batchFields)
			m.completeIdx = noCompletionIndex
			m.batchFields[m.batchFocus].Focus()
			return m, nil

		case key.Matches(msg, m.keys.CompleteNext):
			if m.moveBatchCompletion(1) {
				return m, nil
			}

		case key.Matches(msg, m.keys.CompletePrev):
			if m.moveBatchCompletion(-1) {
				return m, nil
			}

		case key.Matches(msg, m.keys.CompletePick):
			if m.acceptBatchCompletion(false) {
				return m, nil
			}
		}
	}

	var cmd tea.Cmd
	before := m.batchFields[m.batchFocus].Value()
	m.batchFields[m.batchFocus], cmd = m.batchFields[m.batchFocus].Update(msg)
	if m.batchFields[m.batchFocus].Value() != before {
		m.completeIdx = noCompletionIndex
	}
	return m, cmd
}

func (m Model) batchCompletionCandidates() ([]string, bool) {
	kind, ok := batchCompletionKind(m.batchFocus)
	if !ok || m.batchFocus >= len(m.batchFields) {
		return nil, false
	}
	candidates := authorCompletionCandidates(m.completionCommits(), kind, m.batchFields[m.batchFocus].Value(), maxAuthorCompletions)
	return candidates, len(candidates) > 0
}

func (m Model) completionCommits() []gitops.CommitInfo {
	if len(m.authorHistory) > 0 {
		return m.authorHistory
	}
	return m.commits
}

func (m *Model) moveBatchCompletion(direction int) bool {
	candidates, ok := m.batchCompletionCandidates()
	if !ok {
		return false
	}
	if m.completeIdx == noCompletionIndex {
		if direction > 0 {
			m.completeIdx = 0
		} else {
			m.completeIdx = len(candidates) - 1
		}
	} else {
		m.completeIdx = normalizedCompletionIndex(m.completeIdx+direction, candidates)
	}
	return true
}

func (m *Model) acceptBatchCompletion(requireSelected bool) bool {
	candidates, ok := m.batchCompletionCandidates()
	if !ok {
		return false
	}
	idx := m.completeIdx
	if idx < 0 {
		if requireSelected {
			return false
		}
		idx = 0
	}
	m.batchFields[m.batchFocus].SetValue(candidates[normalizedCompletionIndex(idx, candidates)])
	m.completeIdx = noCompletionIndex
	return true
}

// batchInput is the batch edit screen, validated. Empty fields leave that
// part of every selected commit as it is.
type batchInput struct {
	name, email, message string
	shift, spread, smart time.Duration
}

func (m Model) parseBatchInput() (batchInput, error) {
	field := func(i int) string { return strings.TrimSpace(m.batchFields[i].Value()) }
	in := batchInput{name: field(0), email: field(1), message: field(3)}
	for _, part := range []string{in.name, in.email} {
		if err := gitops.ValidateIdentityPart(part); err != nil {
			return in, err
		}
	}
	for _, duration := range []struct {
		label string
		value string
		into  *time.Duration
	}{{"time adjust", field(2), &in.shift}, {"time spread", field(4), &in.spread}, {"smart adjust", field(5), &in.smart}} {
		if duration.value == "" {
			continue
		}
		parsed, ok := gitops.ParseAdjustment(duration.value)
		if !ok {
			return in, fmt.Errorf("invalid %s %q: use durations like +2h, -30m or 1d", duration.label, duration.value)
		}
		*duration.into = parsed
	}
	return in, nil
}

// batchChange applies the batch fields on top of the commit's queued change.
// Dropped and folded commits are left alone (ok is false).
func batchChange(commit gitops.CommitInfo, queued *gitops.ForgeChange, in batchInput) (change gitops.ForgeChange, ok bool) {
	change = gitops.ForgeChange{OriginalHash: commit.Hash}
	if queued != nil {
		if queued.Operation != gitops.ForgeEdit {
			return change, false
		}
		change = *queued
	}
	if in.name != "" || in.email != "" {
		author := gitops.AuthorInfo{Name: commit.AuthorName, Email: commit.AuthorEmail}
		if change.NewAuthor != nil {
			author = *change.NewAuthor
		}
		if in.name != "" {
			author.Name = in.name
		}
		if in.email != "" {
			author.Email = in.email
		}
		change.NewAuthor = &author
	}
	if in.shift != 0 {
		date := commit.AuthorDate
		if change.NewDate != nil {
			date = *change.NewDate
		}
		date = date.Add(in.shift)
		change.NewDate = &date
	}
	if in.message != "" {
		change.NewMessage = in.message
	}
	return change, true
}

func (m Model) applyBatchChanges() (tea.Model, tea.Cmd) {
	in, err := m.parseBatchInput()
	if err != nil {
		m.batchErr = err.Error()
		return m, nil
	}
	m.batchErr = ""
	before := cloneForgeChanges(m.editQueue)
	for _, commit := range m.commits {
		if !m.selectedCommits[commit.Hash.String()] {
			continue
		}
		if change, ok := batchChange(commit, m.editMap[commit.Hash.String()], in); ok && change.HasChanges() {
			m.setChange(change)
		}
	}
	if in.smart != 0 {
		// Smart adjust weighs commits by size; line stats load lazily (and
		// not at all while line diffs are hidden), so fetch what is missing.
		m.loadSelectedLineStats()
		m.shiftDates(calculateSmartTimeAdjust(m.commits, m.selectedCommits, in.smart))
	}
	if in.spread != 0 {
		m.shiftDates(calculateTimeSpread(m.commits, m.selectedCommits, in.spread, m.editMap))
	}
	m.recordUndoIfChanged(before)
	m.selectedCommits = make(map[string]bool)
	m.state = ViewList
	return m, nil
}

// shiftDates moves the queued or original author date of every commit in
// shifts by its duration; dropped and folded commits keep theirs.
func (m *Model) shiftDates(shifts map[string]time.Duration) {
	for _, commit := range m.commits {
		shift := shifts[commit.Hash.String()]
		if shift == 0 {
			continue
		}
		if change, ok := batchChange(commit, m.editMap[commit.Hash.String()], batchInput{shift: shift}); ok {
			m.setChange(change)
		}
	}
}

func (m Model) renderBatchEditView() string {
	var b strings.Builder
	selectedCount := 0
	for _, v := range m.selectedCommits {
		if v {
			selectedCount++
		}
	}

	b.WriteString(titleStyle.Render(fmt.Sprintf("Batch Edit: %d commits", selectedCount)))
	b.WriteString("\n\n")

	labels := []string{
		"Author Name",
		"Author Email",
		"Time Adjust",
		"Message",
		"Time Spread",
		"Smart Adjust",
	}
	placeholders := []string{
		"(empty = keep original)",
		"(empty = keep original)",
		"e.g., -2h, +1d, -30m",
		"(empty = keep original)",
		"e.g., +1h, -30m (weighted)",
		"e.g., +10h (size/type weighted)",
	}

	for i, input := range m.batchFields {
		prefix := "  "
		if i == m.batchFocus {
			prefix = "> "
		}
		b.WriteString(prefix + labelStyle.Render(labels[i]+": "))
		b.WriteString(input.View())
		b.WriteString(" " + statusStyle.Render(placeholders[i]))
		b.WriteString("\n")
		if i == m.batchFocus {
			if line := m.renderBatchCompletionLine(); line != "" {
				b.WriteString(line)
				b.WriteString("\n")
			}
		}
		b.WriteString("\n")
	}

	if m.batchErr != "" {
		b.WriteString(errorStyle.Render("Cannot apply: " + m.batchErr))
		b.WriteString("\n")
	}
	b.WriteString("\n")
	actions := []footerAction{{key: "tab", label: "next"}}
	if _, ok := batchCompletionKind(m.batchFocus); ok {
		actions = append(actions, footerAction{key: "←/→", label: "complete"})
		if m.completeIdx >= 0 {
			actions = append(actions, footerAction{key: "enter", label: "accept"})
		} else {
			actions = append(actions, footerAction{key: "enter", label: "apply"})
		}
	} else {
		actions = append(actions, footerAction{key: "enter", label: "apply"})
	}
	actions = append(actions,
		footerAction{key: "shift+enter", label: "next"},
		footerAction{key: "esc", label: "cancel"},
	)
	b.WriteString(renderFooter(actions, m.width))

	return b.String()
}

func (m Model) renderBatchCompletionLine() string {
	candidates, ok := m.batchCompletionCandidates()
	if !ok {
		return ""
	}
	return renderCompletionLine(candidates, m.completeIdx)
}
