package tui

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Jan/git-backtrack/internal/gitops"
)

func (m Model) handleConfirmKey(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		switch {
		case key.Matches(msg, m.keys.Cancel):
			m.state = ViewList
			return m, nil

		case key.Matches(msg, m.keys.Confirm):
			if m.planErr != nil || m.plan == nil {
				return m, nil
			}
			// Apply creates the backup itself, right before refs move.
			rewriter := gitops.NewHistoryRewriter(m.repo)
			rewriter.AllowUnsigned = m.options.AllowUnsigned
			result, err := rewriter.Apply(m.plan)
			m.plan = nil
			if err != nil {
				m.err = err
			} else {
				m.result = result
				m.pushAccounts, _ = m.repo.ListPushAccounts()
				m.pushIndex = 0
				m.pushStatus = ""
				m.revertStatus = ""
				cmd := m.refresh()
				m.state = ViewResult
				return m, cmd
			}
			m.state = ViewResult
			return m, nil
		}
	}
	return m, nil
}

func (m Model) handleResultKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.Quit):
		return m, tea.Quit
	case m.err == nil && len(m.pushAccounts) > 0 && key.Matches(msg, m.keys.Up):
		m.pushIndex = (m.pushIndex + len(m.pushAccounts) - 1) % len(m.pushAccounts)
		m.pushStatus = ""
		return m, nil
	case m.err == nil && len(m.pushAccounts) > 0 && key.Matches(msg, m.keys.Down):
		m.pushIndex = (m.pushIndex + 1) % len(m.pushAccounts)
		m.pushStatus = ""
		return m, nil
	case m.err == nil && len(m.pushAccounts) > 0 && key.Matches(msg, m.keys.Confirm):
		account := m.pushAccounts[m.pushIndex]
		if err := m.repo.PushWithAccount(account); err != nil {
			m.pushStatus = fmt.Sprintf("Push failed: %v", err)
		} else {
			m.pushStatus = fmt.Sprintf("Pushed with %s %s", account.Email, account.Forge)
		}
		return m, nil
	case m.err == nil && len(m.pushAccounts) > 0 && msg.String() == "F":
		account := m.pushAccounts[m.pushIndex]
		if err := m.repo.ForcePushWithAccount(account); err != nil {
			m.pushStatus = fmt.Sprintf("Force push failed: %v", err)
		} else {
			m.pushStatus = fmt.Sprintf("Force pushed with %s %s", account.Email, account.Forge)
		}
		return m, nil
	case m.err == nil && msg.String() == "R":
		return m.openBackupRestore()
	case key.Matches(msg, m.keys.Confirm):
		return m, tea.Quit
	}
	return m, nil
}

func (m Model) openBackupRestore() (tea.Model, tea.Cmd) {
	rewriter := gitops.NewHistoryRewriter(m.repo)
	backups, err := rewriter.ListBackups()
	if err != nil {
		m.revertStatus = fmt.Sprintf("Failed to list backups: %v", err)
		return m, nil
	}
	if len(backups) == 0 {
		m.revertStatus = "No backups found"
		return m, nil
	}
	m.backups = backups
	m.backupIndex = len(backups) - 1
	m.restorePlan = nil
	m.state = ViewBackupRestore
	return m, nil
}

func (m Model) handleBackupRestoreKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.restorePlan != nil {
		return m.handleRestoreConfirmKey(msg)
	}
	switch {
	case key.Matches(msg, m.keys.Cancel), key.Matches(msg, m.keys.Quit):
		m.state = ViewList
		return m, nil
	case key.Matches(msg, m.keys.Up):
		m.backupIndex = (m.backupIndex + len(m.backups) - 1) % len(m.backups)
		return m, nil
	case key.Matches(msg, m.keys.Down):
		m.backupIndex = (m.backupIndex + 1) % len(m.backups)
		return m, nil
	case key.Matches(msg, m.keys.Confirm):
		if len(m.backups) == 0 {
			m.state = ViewList
			return m, nil
		}
		plan, err := gitops.NewHistoryRewriter(m.repo).PlanRestore(m.backups[m.backupIndex], false)
		if err != nil {
			m.revertStatus = fmt.Sprintf("Restore failed: %v", err)
			m.state = ViewList
			return m, nil
		}
		m.restorePlan = plan
		return m, nil
	}
	return m, nil
}

// handleRestoreConfirmKey applies the restore shown on the confirm screen, or
// goes back to the backup list.
func (m Model) handleRestoreConfirmKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.Cancel), key.Matches(msg, m.keys.Quit):
		m.restorePlan = nil
		return m, nil
	case key.Matches(msg, m.keys.Confirm):
		plan := m.restorePlan
		m.restorePlan = nil
		m.state = ViewList
		if len(plan.Moves) == 0 {
			m.revertStatus = "Nothing to restore from " + plan.Backup
			return m, nil
		}
		result, err := gitops.NewHistoryRewriter(m.repo).Restore(plan)
		if err != nil {
			m.revertStatus = fmt.Sprintf("Restore failed: %v", err)
			return m, nil
		}
		m.revertStatus = m.restoreStatus(plan.Backup, result)
		return m, m.refresh()
	}
	return m, nil
}

func (m Model) restoreStatus(backup string, result *gitops.RestoreResult) string {
	undo := strings.TrimPrefix(result.UndoBackup, "refs/backtrack-backup/")
	if len(result.Recreated) == 0 {
		prefix := "Restored " + backup + " (undo with backup"
		status := prefix + " " + undo + ")"
		if m.width > 0 && lipgloss.Width(status) > m.width {
			return lipgloss.NewStyle().Width(m.width).Render(prefix + "\n" + undo + ")")
		}
		return status
	}
	status := "Restored " + strings.TrimPrefix(backup, "refs/backtrack-backup/")
	if undo != "" {
		status += " (undo backup " + undo + ")"
	}
	names := make([]string, len(result.Recreated))
	for i, ref := range result.Recreated {
		names[i] = strings.TrimPrefix(ref, "refs/heads/")
	}
	wrap := lipgloss.NewStyle().Width(m.width)
	message := wrap.Render(status + "\nRecreated without undo: " + strings.Join(names, ", "))
	if m.height > 0 && lipgloss.Height(message) > m.height-3 {
		return wrap.Render(fmt.Sprintf("%s\nRecreated %d branches without undo (names omitted).", status, len(names)))
	}
	return message
}

func (m Model) renderConfirmView() string {
	var b strings.Builder
	folds := m.foldDisplayIndex()
	renderedFolds := make(map[int]bool)
	itemIndex := 1

	b.WriteString(titleStyle.Render("Confirm Changes"))
	b.WriteString("\n\n")
	noun := "changes"
	if len(m.editQueue) == 1 {
		noun = "change"
	}
	b.WriteString(fmt.Sprintf("About to apply %d queued %s:\n\n", len(m.editQueue), noun))

	for _, change := range m.editQueue {
		if change.Operation == gitops.ForgeCombine {
			fold := folds.ByHash[change.OriginalHash.String()]
			if renderedFolds[fold.ID] {
				continue
			}
			renderedFolds[fold.ID] = true
			b.WriteString(fmt.Sprintf("  %d. Fold %d: %s\n", itemIndex, fold.ID, shortHashList(fold.Hashes)))
			b.WriteString(fmt.Sprintf("     Operation: fold %d commits into one\n", len(fold.Hashes)))
			b.WriteString("\n")
			itemIndex++
			continue
		}

		b.WriteString(fmt.Sprintf("  %d. %s\n", itemIndex, change.OriginalHash.String()[:7]))
		if change.Operation == gitops.ForgeDrop {
			b.WriteString("     Operation: drop commit\n")
			b.WriteString("\n")
			itemIndex++
			continue
		}
		if change.NewAuthor != nil {
			b.WriteString(fmt.Sprintf("     Author: %s <%s>\n", change.NewAuthor.Name, change.NewAuthor.Email))
		}
		if change.NewDate != nil {
			b.WriteString(fmt.Sprintf("     Date: %s\n", formatCommitTime(*change.NewDate, m.options.ShowTimezone)))
		}
		if change.NewMessage != "" {
			fullMsg := strings.ReplaceAll(change.NewMessage, "\n", " ")
			b.WriteString(fmt.Sprintf("     Message: %s\n", fullMsg))
		}
		b.WriteString("\n")
		itemIndex++
	}

	if m.planErr != nil {
		b.WriteString(errorStyle.Render("These changes cannot be applied:"))
		b.WriteString("\n")
		for _, line := range planErrorLines(m.planErr) {
			b.WriteString("  " + line + "\n")
		}
		b.WriteString("\n")
		b.WriteString(renderFooter([]footerAction{{key: "esc", label: "back"}}, m.width))
		return b.String()
	}
	if m.plan != nil {
		b.WriteString(fmt.Sprintf("%d commits get new hashes (including replayed descendants).\n", m.plan.Rewritten()))
		for _, line := range planWarningLines(m.plan) {
			b.WriteString(statusStyle.Render("  ! "+line) + "\n")
		}
		b.WriteString("\n")
	}

	b.WriteString(errorStyle.Render("This will rewrite git history!"))
	b.WriteString("\n\n")
	b.WriteString(renderFooter([]footerAction{
		{key: "enter", label: "confirm"},
		{key: "esc", label: "cancel"},
	}, m.width))

	return b.String()
}

func planErrorLines(err error) []string {
	var planErrs gitops.PlanErrors
	if errors.As(err, &planErrs) {
		lines := make([]string, len(planErrs))
		for i, planErr := range planErrs {
			lines[i] = planErr.Error()
		}
		return lines
	}
	return []string{err.Error()}
}

func planWarningLines(plan *gitops.RewritePlan) []string {
	var lines []string
	for hash, merged := range plan.DroppedMerges {
		lines = append(lines, fmt.Sprintf("dropping merge %s also removes the %d commit(s) it merged in", hash.String()[:7], merged))
	}
	for _, hash := range plan.EmptiedMerges {
		lines = append(lines, fmt.Sprintf("merge %s disappears: everything it merged in is dropped or folded away", hash.String()[:7]))
	}
	for _, hash := range plan.SignaturesRemoved {
		lines = append(lines, fmt.Sprintf("signed commit %s will be unsigned: signing is off (commit.gpgsign)", hash.String()[:7]))
	}
	for tag := range plan.TagsOnRewritten {
		lines = append(lines, fmt.Sprintf("%s stays on the old history (tags never move)", strings.TrimPrefix(tag, "refs/tags/")))
	}
	for _, skipped := range plan.SkippedRefs {
		lines = append(lines, fmt.Sprintf("%s stays on the old history: %s", strings.TrimPrefix(skipped.Ref, "refs/heads/"), skipped.Reason))
	}
	sort.Strings(lines)
	return lines
}

func (m Model) renderResultView() string {
	var b strings.Builder

	if m.err != nil {
		b.WriteString(errorStyle.Render(fmt.Sprintf("Error: %v", m.err)))
		b.WriteString("\n\n")
		b.WriteString(statusStyle.Render("Press any key to exit"))
		return b.String()
	}

	b.WriteString(successStyle.Render("Changes applied successfully!"))
	b.WriteString("\n\n")

	if m.result != nil {
		b.WriteString(fmt.Sprintf("Rewrote %d commits\n", len(m.result.ChangedRefs)))
		if m.result.BackupRef != "" {
			b.WriteString(fmt.Sprintf("Backup: %s\n", m.result.BackupRef))
		}
		for _, skipped := range m.result.SkippedRefs {
			b.WriteString(fmt.Sprintf("Left on the old history: %s (%s)\n", skipped.Ref, skipped.Reason))
		}
		if len(m.result.Unsigned) > 0 {
			b.WriteString(fmt.Sprintf("Left unsigned (no signing key for their author): %s\n", shortHashList(m.result.Unsigned)))
		}
	}
	if len(m.pushAccounts) > 0 {
		b.WriteString("\nPush using:\n")
		for i, account := range m.pushAccounts {
			prefix := "  "
			if i == m.pushIndex {
				prefix = "> "
			}
			b.WriteString(fmt.Sprintf("%s%s (%s token)\n", prefix, account.Email, account.Forge))
		}
		if m.pushStatus != "" {
			b.WriteString("\n")
			b.WriteString(statusStyle.Render(m.pushStatus))
			b.WriteString("\n")
		}
	}
	if m.revertStatus != "" {
		b.WriteString("\n")
		b.WriteString(statusStyle.Render(m.revertStatus))
		b.WriteString("\n")
	}

	b.WriteString("\n")
	if len(m.pushAccounts) > 0 {
		b.WriteString(renderFooter([]footerAction{
			{key: "↑/↓", label: "account"},
			{key: "enter", label: "push lease"},
			{key: "F", label: "force push"},
			{key: "R", label: "revert"},
			{key: "q", label: "exit"},
		}, m.width))
	} else {
		b.WriteString(renderFooter([]footerAction{
			{key: "R", label: "revert"},
			{key: "enter/q", label: "exit"},
		}, m.width))
	}

	return b.String()
}

func (m Model) renderBackupRestoreView() string {
	if m.restorePlan != nil {
		return m.renderRestoreConfirmView()
	}
	var b strings.Builder
	b.WriteString(titleStyle.Render("Restore Backup"))
	b.WriteString("\n\n")
	if len(m.backups) == 0 {
		b.WriteString(statusStyle.Render("No backups found"))
		b.WriteString("\n\n")
	} else {
		for i, backup := range m.backups {
			prefix := "  "
			if i == m.backupIndex {
				prefix = "> "
			}
			b.WriteString(prefix)
			b.WriteString(backup)
			if gitops.IsRestoreBackup(backup) {
				b.WriteString(statusStyle.Render("  (taken by a restore)"))
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	b.WriteString(renderFooter([]footerAction{
		{key: "↑/↓", label: "backup"},
		{key: "enter", label: "review"},
		{key: "esc/q", label: "cancel"},
	}, m.width))
	return b.String()
}

// renderRestoreConfirmView lists every branch the chosen restore moves or
// leaves alone before anything changes.
func (m Model) renderRestoreConfirmView() string {
	plan := m.restorePlan
	var b strings.Builder
	b.WriteString(titleStyle.Render("Restore " + strings.TrimPrefix(plan.Backup, "refs/backtrack-backup/")))
	b.WriteString("\n\n")
	if len(plan.Moves) == 0 {
		b.WriteString(statusStyle.Render("No branch would move."))
		b.WriteString("\n")
	}
	recreated := 0
	for _, move := range plan.Moves {
		from := "(deleted)"
		if move.From.IsZero() {
			recreated++
		} else {
			from = move.From.String()[:7]
		}
		fmt.Fprintf(&b, "  %s: %s -> %s\n", move.Ref.Short(), from, move.To.String()[:7])
	}
	for _, skipped := range plan.Skipped {
		b.WriteString(statusStyle.Render(fmt.Sprintf("  %s kept: %s", strings.TrimPrefix(skipped.Ref, "refs/heads/"), skipped.Reason)))
		b.WriteString("\n")
	}
	if len(plan.Moves) > 0 {
		b.WriteString("\n")
		status := "The moved branches are saved as a new backup first, so this restore can be undone."
		if recreated == len(plan.Moves) {
			status = "This restore only recreates deleted branches. There is no undo backup."
		} else if recreated > 0 {
			status = "Undo covers existing branches only. Recreated branches will stay in place."
		}
		style := statusStyle
		if recreated > 0 {
			style = style.Width(m.width)
		}
		b.WriteString(style.Render(status))
		b.WriteString("\n")
	}
	b.WriteString("\n")
	b.WriteString(renderFooter([]footerAction{
		{key: "enter", label: "restore"},
		{key: "esc", label: "back"},
	}, m.width))
	return b.String()
}
