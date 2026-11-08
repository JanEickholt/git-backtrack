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

func (m Model) applyBatchChanges() (tea.Model, tea.Cmd) {
	name := strings.TrimSpace(m.batchFields[0].Value())
	email := strings.TrimSpace(m.batchFields[1].Value())
	timeAdjust := strings.TrimSpace(m.batchFields[2].Value())
	newMessage := strings.TrimSpace(m.batchFields[3].Value())
	timeSpread := strings.TrimSpace(m.batchFields[4].Value())
	smartAdjust := strings.TrimSpace(m.batchFields[5].Value())
	before := cloneForgeChanges(m.editQueue)

	if m.editMap == nil {
		m.editMap = make(map[string]*gitops.ForgeChange)
	}

	// Parse time spread duration if provided
	var timeSpreadDuration time.Duration
	var hasTimeSpread bool
	if timeSpread != "" {
		if d, ok := parseDuration(timeSpread); ok {
			timeSpreadDuration = d
			hasTimeSpread = true
		}
	}

	var smartAdjustDuration time.Duration
	var hasSmartAdjust bool
	if smartAdjust != "" {
		if d, ok := parseDuration(smartAdjust); ok {
			smartAdjustDuration = d
			hasSmartAdjust = true
		}
	}

	for hashStr, selected := range m.selectedCommits {
		if !selected {
			continue
		}

		var commit *gitops.CommitInfo
		for i := range m.commits {
			if m.commits[i].Hash.String() == hashStr {
				commit = &m.commits[i]
				break
			}
		}
		if commit == nil {
			continue
		}

		// Start with existing change if any, otherwise create new
		var change gitops.ForgeChange
		existingChange := m.editMap[hashStr]
		if existingChange != nil && (existingChange.Operation == gitops.ForgeDrop || existingChange.Operation == gitops.ForgeCombine) {
			continue
		}
		if existingChange != nil {
			change = *existingChange // Copy existing changes
		} else {
			change = gitops.ForgeChange{
				OriginalHash: commit.Hash,
			}
		}

		// Merge author changes: preserve existing values if new ones are empty
		if name != "" || email != "" {
			newAuthor := &gitops.AuthorInfo{
				Name:  name,
				Email: email,
			}
			// Preserve existing modified values if batch input is empty
			if existingChange != nil && existingChange.NewAuthor != nil {
				if name == "" {
					newAuthor.Name = existingChange.NewAuthor.Name
				}
				if email == "" {
					newAuthor.Email = existingChange.NewAuthor.Email
				}
			} else {
				// Use original commit values if batch input is empty
				if name == "" {
					newAuthor.Name = commit.AuthorName
				}
				if email == "" {
					newAuthor.Email = commit.AuthorEmail
				}
			}
			change.NewAuthor = newAuthor
		}

		// Merge time adjustment: accumulate on top of existing modified date
		if timeAdjust != "" {
			// Start from existing modified date if present, otherwise from original
			baseDate := commit.AuthorDate
			if existingChange != nil && existingChange.NewDate != nil {
				baseDate = *existingChange.NewDate
			}
			adjustedDate, err := adjustTime(baseDate, timeAdjust)
			if err == nil {
				change.NewDate = &adjustedDate
			}
		}

		// Merge message: use provided message, otherwise preserve existing
		if newMessage != "" {
			change.NewMessage = newMessage
		} else if existingChange != nil && existingChange.NewMessage != "" {
			// Preserve existing message change
			change.NewMessage = existingChange.NewMessage
		}

		if change.HasChanges() {
			if m.editMap[hashStr] != nil {
				for i, c := range m.editQueue {
					if c.OriginalHash.String() == hashStr {
						changeCopy := change
						m.editQueue[i] = changeCopy
						break
					}
				}
			} else {
				changeCopy := change
				m.editQueue = append(m.editQueue, changeCopy)
			}
		} else if m.editMap != nil && m.editMap[hashStr] != nil {
			newQueue := make([]gitops.ForgeChange, 0, len(m.editQueue))
			for _, c := range m.editQueue {
				if c.OriginalHash.String() != hashStr {
					newQueue = append(newQueue, c)
				}
			}
			m.editQueue = newQueue
		}
	}

	// Rebuild editMap pointers since slice modifications may have invalidated them
	m.editMap = make(map[string]*gitops.ForgeChange)
	for i := range m.editQueue {
		m.editMap[m.editQueue[i].OriginalHash.String()] = &m.editQueue[i]
	}

	if hasSmartAdjust {
		// Smart adjust weighs commits by size; line stats load lazily (and
		// not at all while line diffs are hidden), so fetch what is missing.
		m.loadSelectedLineStats()
		smartAdjustMap := calculateSmartTimeAdjust(m.commits, m.selectedCommits, smartAdjustDuration)
		for hashStr, smartDuration := range smartAdjustMap {
			if smartDuration == 0 {
				continue
			}
			existingChange := m.editMap[hashStr]
			if existingChange != nil && existingChange.Operation != gitops.ForgeEdit {
				continue
			}
			var change gitops.ForgeChange
			if existingChange != nil {
				change = *existingChange
			} else {
				for i := range m.commits {
					if m.commits[i].Hash.String() == hashStr {
						change = gitops.ForgeChange{OriginalHash: m.commits[i].Hash}
						break
					}
				}
			}

			baseDate := change.NewDate
			if baseDate == nil {
				for i := range m.commits {
					if m.commits[i].Hash.String() == hashStr {
						baseDate = &m.commits[i].AuthorDate
						break
					}
				}
			}
			if baseDate != nil {
				newDate := baseDate.Add(smartDuration)
				change.NewDate = &newDate
			}

			if existingChange != nil {
				for i, c := range m.editQueue {
					if c.OriginalHash.String() == hashStr {
						m.editQueue[i] = change
						break
					}
				}
			} else {
				m.editQueue = append(m.editQueue, change)
			}
		}

		m.editMap = make(map[string]*gitops.ForgeChange)
		for i := range m.editQueue {
			m.editMap[m.editQueue[i].OriginalHash.String()] = &m.editQueue[i]
		}
	}

	if hasTimeSpread {
		timeSpreadMap := calculateTimeSpread(m.commits, m.selectedCommits, timeSpreadDuration, m.editMap)
		for hashStr, spreadDuration := range timeSpreadMap {
			if spreadDuration == 0 {
				continue
			}
			existingChange := m.editMap[hashStr]
			if existingChange != nil && existingChange.Operation != gitops.ForgeEdit {
				continue
			}
			var change gitops.ForgeChange
			if existingChange != nil {
				change = *existingChange
			} else {
				for i := range m.commits {
					if m.commits[i].Hash.String() == hashStr {
						change = gitops.ForgeChange{
							OriginalHash: m.commits[i].Hash,
						}
						break
					}
				}
			}

			baseDate := change.NewDate
			if baseDate == nil {
				for i := range m.commits {
					if m.commits[i].Hash.String() == hashStr {
						baseDate = &m.commits[i].AuthorDate
						break
					}
				}
			}
			if baseDate != nil {
				newDate := baseDate.Add(spreadDuration)
				change.NewDate = &newDate
			}

			if existingChange != nil {
				for i, c := range m.editQueue {
					if c.OriginalHash.String() == hashStr {
						m.editQueue[i] = change
						break
					}
				}
			} else {
				m.editQueue = append(m.editQueue, change)
			}
		}

		m.editMap = make(map[string]*gitops.ForgeChange)
		for i := range m.editQueue {
			m.editMap[m.editQueue[i].OriginalHash.String()] = &m.editQueue[i]
		}
	}

	m.recordUndoIfChanged(before)
	m.selectedCommits = make(map[string]bool)
	m.state = ViewList
	return m, nil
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
