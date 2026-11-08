package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/Jan/git-backtrack/internal/gitops"
)

type EditField int

const (
	FieldName EditField = iota
	Email
	Date
	Time
	CommitterDate
	Message
	editFieldCount
)

func (m *Model) initEditFields() {
	m.editFields = make([]textinput.Model, int(Message))

	commit := m.editingCommit
	existingChange := m.editMap[commit.Hash.String()]

	// Dates are shown and typed in the commit's own time zone, which an edit
	// keeps.
	zone := commit.AuthorDate.Location()
	name := commit.AuthorName
	email := commit.AuthorEmail
	date := commit.AuthorDate.Format("2006-01-02")
	timeStr := commit.AuthorDate.Format("15:04:05")
	msg := commit.Message
	committerDate := ""

	if existingChange != nil {
		if existingChange.NewAuthor != nil {
			name = existingChange.NewAuthor.Name
			email = existingChange.NewAuthor.Email
		}
		if existingChange.NewDate != nil {
			date = existingChange.NewDate.In(zone).Format("2006-01-02")
			timeStr = existingChange.NewDate.In(zone).Format("15:04:05")
		}
		if existingChange.NewMessage != "" {
			msg = existingChange.NewMessage
		}
		if existingChange.NewCommitterDate != nil {
			committerDate = existingChange.NewCommitterDate.In(zone).Format("2006-01-02 15:04:05")
		}
	}
	msg = displayCommitMessage(msg)

	m.editFields[FieldName] = textinput.New()
	m.editFields[FieldName].Placeholder = "Author name"
	m.editFields[FieldName].SetValue(name)
	m.editFields[FieldName].Width = 40
	m.editFields[FieldName].Focus()

	m.editFields[Email] = textinput.New()
	m.editFields[Email].Placeholder = "email@example.com"
	m.editFields[Email].SetValue(email)
	m.editFields[Email].Width = 40

	m.editFields[Date] = textinput.New()
	m.editFields[Date].Placeholder = "YYYY-MM-DD"
	m.editFields[Date].SetValue(date)
	m.editFields[Date].Width = 40

	m.editFields[Time] = textinput.New()
	m.editFields[Time].Placeholder = "HH:MM:SS"
	m.editFields[Time].SetValue(timeStr)
	m.editFields[Time].Width = 40

	m.editFields[CommitterDate] = textinput.New()
	m.editFields[CommitterDate].Placeholder = "automatic"
	m.editFields[CommitterDate].SetValue(committerDate)
	m.editFields[CommitterDate].Width = 40

	m.messageField = textarea.New()
	m.messageField.Placeholder = "Commit message"
	m.messageField.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("shift+enter", "alt+enter"), key.WithHelp("shift+enter", "newline"))
	m.messageField.SetValue(msg)
	m.messageField.SetWidth(60)
	m.messageField.SetHeight(messageHeight(msg))

	m.focusField = FieldName
	m.completeIdx = noCompletionIndex
}

func messageHeight(msg string) int {
	if msg == "" {
		return 3
	}
	lines := strings.Count(msg, "\n") + 1
	height := lines + 2
	if height < 3 {
		height = 3
	}
	if height > 10 {
		height = 10
	}
	return height
}

func displayCommitMessage(message string) string {
	message = stripTerminalControls(message)
	lines := strings.Split(message, "\n")
	for i, line := range lines {
		normalized := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(line), " ", ""))
		if strings.HasPrefix(normalized, "#conflicts") || strings.HasPrefix(normalized, "#conflics") {
			return strings.TrimRight(strings.Join(lines[:i], "\n"), "\n")
		}
	}
	return message
}

func stripTerminalControls(value string) string {
	var b strings.Builder
	skippingEscape := false
	skippingCSI := false
	for _, r := range value {
		if skippingCSI {
			if r >= 0x40 && r <= 0x7e {
				skippingCSI = false
			}
			continue
		}
		if skippingEscape {
			if r == '[' {
				skippingCSI = true
			}
			skippingEscape = false
			continue
		}
		if r == 0x1b {
			skippingEscape = true
			continue
		}
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (m Model) handleEditKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd

	switch {
	case key.Matches(msg, m.keys.Cancel):
		m.state = ViewList
		m.editingCommit = nil
		return m, nil

	case key.Matches(msg, m.keys.Confirm):
		if _, ok := editCompletionKind(m.focusField); ok {
			if m.acceptEditCompletion(true) {
				return m, nil
			}
		}
		change, err := m.buildForgeChange()
		if err != nil {
			m.editErr = err.Error()
			return m, nil
		}
		m.editErr = ""
		before := cloneForgeChanges(m.editQueue)
		hashStr := change.OriginalHash.String()
		if fold := m.editMap[hashStr]; fold != nil && fold.Operation == gitops.ForgeCombine && fold.CombineAnchor == change.OriginalHash {
			// The folded commit takes its anchor's metadata, so editing the
			// anchor edits the fold instead of dissolving it.
			folded := *fold
			folded.NewAuthor, folded.NewDate, folded.NewCommitterDate, folded.NewMessage = change.NewAuthor, change.NewDate, change.NewCommitterDate, change.NewMessage
			m.setChange(folded)
			m.recordUndoIfChanged(before)
			m.state = ViewList
			m.editingCommit = nil
			return m, nil
		}
		// The edit replaces whatever was queued for this commit; a fold must
		// not keep a member that no longer folds.
		m.dissolveFolds([]string{hashStr})

		if change.HasChanges() {
			if m.editMap == nil {
				m.editMap = make(map[string]*gitops.ForgeChange)
			}
			if m.editMap[hashStr] != nil {
				for i, c := range m.editQueue {
					if c.OriginalHash.String() == hashStr {
						changeCopy := change
						m.editQueue[i] = changeCopy
						m.editMap[hashStr] = &m.editQueue[i]
						break
					}
				}
			} else {
				changeCopy := change
				m.editQueue = append(m.editQueue, changeCopy)
				m.editMap[hashStr] = &m.editQueue[len(m.editQueue)-1]
			}
		} else if m.editMap != nil && m.editMap[hashStr] != nil {
			delete(m.editMap, hashStr)
			newQueue := make([]gitops.ForgeChange, 0, len(m.editQueue))
			for _, c := range m.editQueue {
				if c.OriginalHash.String() != hashStr {
					newQueue = append(newQueue, c)
				}
			}
			m.editQueue = newQueue
			// Rebuild editMap pointers since slice backing array may have changed
			for i := range m.editQueue {
				m.editMap[m.editQueue[i].OriginalHash.String()] = &m.editQueue[i]
			}
		}
		m.recordUndoIfChanged(before)
		m.state = ViewList
		m.editingCommit = nil
		return m, nil

	case key.Matches(msg, m.keys.Tab),
		key.Matches(msg, m.keys.ShiftEnter) && m.focusField != Message:
		if m.focusField == Message {
			m.messageField.Blur()
		} else {
			m.editFields[m.focusField].Blur()
		}
		m.focusField = (m.focusField + 1) % editFieldCount
		m.completeIdx = noCompletionIndex
		if m.focusField == Message {
			m.messageField.Focus()
		} else {
			m.editFields[m.focusField].Focus()
		}
		return m, nil

	case key.Matches(msg, m.keys.ShiftTab):
		if m.focusField == Message {
			m.messageField.Blur()
		} else {
			m.editFields[m.focusField].Blur()
		}
		m.focusField = (m.focusField + editFieldCount - 1) % editFieldCount
		m.completeIdx = noCompletionIndex
		if m.focusField == Message {
			m.messageField.Focus()
		} else {
			m.editFields[m.focusField].Focus()
		}
		return m, nil

	case key.Matches(msg, m.keys.CompleteNext):
		if m.moveEditCompletion(1) {
			return m, nil
		}

	case key.Matches(msg, m.keys.CompletePrev):
		if m.moveEditCompletion(-1) {
			return m, nil
		}

	case key.Matches(msg, m.keys.CompletePick):
		if m.acceptEditCompletion(false) {
			return m, nil
		}
	}

	if m.focusField == Message {
		m.messageField, cmd = m.messageField.Update(msg)
	} else {
		before := m.editFields[m.focusField].Value()
		m.editFields[m.focusField], cmd = m.editFields[m.focusField].Update(msg)
		if m.editFields[m.focusField].Value() != before {
			m.completeIdx = noCompletionIndex
		}
	}
	return m, cmd
}

func (m Model) editCompletionCandidates() ([]string, bool) {
	kind, ok := editCompletionKind(m.focusField)
	if !ok || int(m.focusField) >= len(m.editFields) {
		return nil, false
	}
	candidates := authorCompletionCandidates(m.completionCommits(), kind, m.editFields[m.focusField].Value(), maxAuthorCompletions)
	return candidates, len(candidates) > 0
}

func (m *Model) moveEditCompletion(direction int) bool {
	candidates, ok := m.editCompletionCandidates()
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

func (m *Model) acceptEditCompletion(requireSelected bool) bool {
	candidates, ok := m.editCompletionCandidates()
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
	m.editFields[m.focusField].SetValue(candidates[normalizedCompletionIndex(idx, candidates)])
	m.completeIdx = noCompletionIndex
	return true
}

// parseCommitterDate reads the edit screen's committer date: empty leaves it
// to the engine (kept, or following a changed author date by 60-150s).
func parseCommitterDate(value string, zone *time.Location) (*time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04", time.RFC3339} {
		if parsed, err := time.ParseInLocation(layout, value, zone); err == nil {
			return &parsed, nil
		}
	}
	return nil, fmt.Errorf("invalid committer date %q: use YYYY-MM-DD HH:MM:SS or leave it empty", value)
}

// buildForgeChange turns the edit screen into a change, refusing input that
// would otherwise be dropped or written as a broken commit.
func (m Model) buildForgeChange() (gitops.ForgeChange, error) {
	change := gitops.ForgeChange{
		OriginalHash: m.editingCommit.Hash,
	}

	name := strings.TrimSpace(m.editFields[FieldName].Value())
	email := strings.TrimSpace(m.editFields[Email].Value())
	if name != m.editingCommit.AuthorName || email != m.editingCommit.AuthorEmail {
		author := gitops.AuthorInfo{Name: name, Email: email}
		if err := author.Validate(); err != nil {
			return change, err
		}
		change.NewAuthor = &author
	}

	zone := m.editingCommit.AuthorDate.Location()
	newDateTime, err := parseDateTime(m.editFields[Date].Value(), m.editFields[Time].Value(), zone)
	if err != nil {
		return change, fmt.Errorf("invalid date or time: %w", err)
	}
	if !newDateTime.Equal(m.editingCommit.AuthorDate) {
		if err := gitops.ValidateCommitDate(newDateTime); err != nil {
			return change, fmt.Errorf("author date %w", err)
		}
		change.NewDate = &newDateTime
	}
	committerDate, err := parseCommitterDate(m.editFields[CommitterDate].Value(), zone)
	if err != nil {
		return change, err
	}
	if committerDate != nil {
		if err := gitops.ValidateCommitDate(*committerDate); err != nil {
			return change, fmt.Errorf("committer date %w", err)
		}
	}
	change.NewCommitterDate = committerDate

	if message := m.messageField.Value(); message != displayCommitMessage(m.editingCommit.Message) {
		if err := gitops.ValidateMessage(message); err != nil {
			return change, err
		}
		change.NewMessage = message
	}

	return change, nil
}

func (m Model) renderEditView() string {
	if m.editingCommit == nil {
		return ""
	}

	var b strings.Builder

	b.WriteString(titleStyle.Render(fmt.Sprintf("Edit Commit: %s", m.editingCommit.ShortHash)))
	b.WriteString("\n\n")

	zone := m.editingCommit.AuthorDate.Format("-0700")
	labels := []string{"Author Name", "Author Email", "Date (YYYY-MM-DD)", "Time (HH:MM:SS, " + zone + ")", "Committer date (YYYY-MM-DD HH:MM:SS, " + zone + ", empty = automatic)"}
	for i, input := range m.editFields {
		prefix := "  "
		if i == int(m.focusField) {
			prefix = "> "
		}
		b.WriteString(prefix + labelStyle.Render(labels[i]+": "))
		if i == int(m.focusField) {
			b.WriteString(editStyle.Render(input.View()))
		} else {
			b.WriteString(statusStyle.Render(input.View()))
		}
		b.WriteString("\n")
		if i == int(m.focusField) {
			if line := m.renderEditCompletionLine(); line != "" {
				b.WriteString(line)
				b.WriteString("\n")
			}
		}
		b.WriteString("\n")
	}

	prefix := "  "
	if m.focusField == Message {
		prefix = "> "
	}
	b.WriteString(prefix + labelStyle.Render("Message:"))
	b.WriteString("\n")
	if m.focusField == Message {
		b.WriteString(editStyle.Render(m.messageField.View()))
	} else {
		b.WriteString(statusStyle.Render(m.messageField.View()))
	}
	b.WriteString("\n\n")

	b.WriteString(statusStyle.Render("Original: "))
	b.WriteString(fmt.Sprintf("%s <%s> %s",
		m.editingCommit.AuthorName,
		m.editingCommit.AuthorEmail,
		formatCommitTime(m.editingCommit.AuthorDate, m.options.ShowTimezone)))
	b.WriteString("\n")
	b.WriteString(statusStyle.Render("Original Message:"))
	b.WriteString("\n")
	b.WriteString(displayCommitMessage(m.editingCommit.Message))
	b.WriteString("\n\n")
	if m.editErr != "" {
		b.WriteString(errorStyle.Render("Cannot save: " + m.editErr))
		b.WriteString("\n\n")
	}

	actions := []footerAction{{key: "tab", label: "next"}}
	if _, ok := editCompletionKind(m.focusField); ok {
		actions = append(actions, footerAction{key: "←/→", label: "complete"})
		if m.completeIdx >= 0 {
			actions = append(actions, footerAction{key: "enter", label: "accept"})
		} else {
			actions = append(actions, footerAction{key: "enter", label: "save"})
		}
	} else {
		actions = append(actions, footerAction{key: "enter", label: "save"})
		if m.focusField == Message {
			actions = append(actions, footerAction{key: "shift+enter", label: "newline"})
		}
	}
	if m.focusField != Message {
		actions = append(actions, footerAction{key: "shift+enter", label: "next"})
	}
	actions = append(actions, footerAction{key: "esc", label: "cancel"})
	b.WriteString(renderFooter(actions, m.width))

	return b.String()
}

func (m Model) renderEditCompletionLine() string {
	candidates, ok := m.editCompletionCandidates()
	if !ok {
		return ""
	}
	return renderCompletionLine(candidates, m.completeIdx)
}

func renderCompletionLine(candidates []string, selected int) string {
	if len(candidates) == 0 {
		return ""
	}
	parts := make([]string, 0, len(candidates))
	for i, candidate := range candidates {
		text := " " + candidate + " "
		if selected != noCompletionIndex && i == normalizedCompletionIndex(selected, candidates) {
			parts = append(parts, completeHitStyle.Render(text))
		} else {
			parts = append(parts, completeStyle.Render(text))
		}
	}
	return "    " + completeStyle.Render("complete ") + strings.Join(parts, completeStyle.Render(" "))
}
