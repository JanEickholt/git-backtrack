package tui

import (
	"strings"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Jan/git-backtrack/internal/gitops"
)

type SettingItem int

const (
	SettingOverviewMode SettingItem = iota
	SettingGraphOrder
	SettingTimezone
	SettingEmail
	SettingLineDiffs
	SettingAllowUnsigned
	SettingAuthKeys
	settingCount
)

func (m Model) handleSettingsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.Cancel), key.Matches(msg, m.keys.Quit), key.Matches(msg, m.keys.Settings):
		m.state = ViewList
		return m, nil

	case key.Matches(msg, m.keys.Up):
		m.settingsIndex = (m.settingsIndex + int(settingCount) - 1) % int(settingCount)
		return m, nil

	case key.Matches(msg, m.keys.Down):
		m.settingsIndex = (m.settingsIndex + 1) % int(settingCount)
		return m, nil

	case key.Matches(msg, m.keys.Confirm), key.Matches(msg, m.keys.Select):
		if SettingItem(m.settingsIndex) == SettingAuthKeys {
			m.initAuthFields()
			m.state = ViewAuthSettings
			return m, nil
		}
		cmd := m.toggleSetting(SettingItem(m.settingsIndex))
		m.updateListScrollOffset(m.visibleListRows())
		return m, cmd
	}
	return m, nil
}

func (m *Model) toggleSetting(item SettingItem) tea.Cmd {
	switch item {
	case SettingOverviewMode:
		m.cycleOverviewMode()
	case SettingGraphOrder:
		m.cycleGraphOrder()
	case SettingTimezone:
		m.options.ShowTimezone = !m.options.ShowTimezone
	case SettingEmail:
		m.options.ShowEmail = !m.options.ShowEmail
	case SettingLineDiffs:
		m.options.HideLineDiffs = !m.options.HideLineDiffs
		return loadLineStatsBatchCmd(m.repo, m.currentBranch, m.commits, m.firstUnloadedLineDiffIndex())
	case SettingAllowUnsigned:
		m.options.AllowUnsigned = !m.options.AllowUnsigned
	}
	return nil
}

func (m *Model) initAuthFields() {
	m.authFields = make([]textinput.Model, 5)
	email := m.defaultAuthEmail()
	m.authEmails = m.authEmailCandidates(email)
	if !containsString(m.authEmails, strings.ToLower(strings.TrimSpace(email))) && len(m.authEmails) > 0 {
		email = m.authEmails[0]
	}
	m.authEmail = indexOfString(m.authEmails, strings.ToLower(strings.TrimSpace(email)))
	cfg := &gitops.MailAuthConfig{Email: email}
	if email != "" {
		if existing, err := m.repo.GetGlobalMailAuthConfig(email); err == nil {
			cfg = existing
		}
	}
	placeholders := []string{"email@example.com", "GitHub token", "GitLab token", "GPG private key path", "SSH private key path"}
	values := []string{cfg.Email, cfg.GitHubToken, cfg.GitLabToken, cfg.GPGPrivateKeyPath, cfg.SSHPrivateKeyPath}
	for i := range m.authFields {
		m.authFields[i] = textinput.New()
		m.authFields[i].Placeholder = placeholders[i]
		m.authFields[i].SetValue(values[i])
		m.authFields[i].Width = 60
	}
	m.authFields[0].Focus()
	m.authFocus = 0
}

func (m *Model) loadAuthEmail(email string) {
	email = strings.TrimSpace(email)
	if len(m.authFields) < 5 {
		return
	}
	cfg := &gitops.MailAuthConfig{Email: email}
	if email != "" {
		if existing, err := m.repo.GetGlobalMailAuthConfig(email); err == nil {
			cfg = existing
		}
	}
	values := []string{cfg.Email, cfg.GitHubToken, cfg.GitLabToken, cfg.GPGPrivateKeyPath, cfg.SSHPrivateKeyPath}
	for i, value := range values {
		m.authFields[i].SetValue(value)
	}
}

func (m Model) authEmailCandidates(current string) []string {
	emails := make([]string, 0)
	add := func(email string) {
		email = strings.ToLower(strings.TrimSpace(email))
		if email == "" || containsString(emails, email) {
			return
		}
		emails = append(emails, email)
	}
	for _, commit := range m.commits {
		add(commit.AuthorEmail)
	}
	emails = append(emails, "")
	return emails
}

func containsString(values []string, value string) bool {
	return indexOfString(values, value) >= 0
}

func indexOfString(values []string, value string) int {
	for i, item := range values {
		if item == value {
			return i
		}
	}
	return -1
}

func (m Model) defaultAuthEmail() string {
	if len(m.commits) > 0 {
		idx := m.list.Index()
		if idx >= 0 && idx < len(m.commits) && strings.TrimSpace(m.commits[idx].AuthorEmail) != "" {
			return strings.TrimSpace(m.commits[idx].AuthorEmail)
		}
	}
	if id, err := m.repo.GetUserIdentity(); err == nil && id != nil {
		return strings.TrimSpace(id.Email)
	}
	return ""
}

func (m Model) handleAuthSettingsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	save := func() {
		if len(m.authFields) >= 5 {
			email := m.authFields[0].Value()
			if strings.TrimSpace(email) == "" {
				return
			}
			cfg := gitops.MailAuthConfig{Email: email}
			if existing, err := m.repo.GetGlobalMailAuthConfig(email); err == nil {
				cfg = *existing
			}
			cfg.Email = email
			cfg.GitHubToken = m.authFields[1].Value()
			cfg.GitLabToken = m.authFields[2].Value()
			// A key field left as it was keeps the configured key, including
			// one imported or picked from the keyring with `auth set`, which
			// the field cannot show; only an edited or cleared path changes it.
			gpgPath := strings.TrimSpace(m.authFields[3].Value())
			switch {
			case gpgPath == strings.TrimSpace(cfg.GPGPrivateKeyPath):
			case gpgPath != "":
				privateKey, fingerprint, keyID, err := gitops.ReadGPGPrivateKey(gpgPath)
				if err != nil {
					m.err = err
					return
				}
				cfg.GPGPrivateKey = privateKey
				cfg.GPGFingerprint = fingerprint
				cfg.GPGKeyID = keyID
				cfg.GPGKey = ""
				cfg.GPGPrivateKeyPath = gpgPath
			default:
				cfg.GPGPrivateKey = ""
				cfg.GPGFingerprint = ""
				cfg.GPGKeyID = ""
				cfg.GPGPrivateKeyPath = ""
			}
			sshPath := strings.TrimSpace(m.authFields[4].Value())
			switch {
			case sshPath == strings.TrimSpace(cfg.SSHPrivateKeyPath):
			case sshPath != "":
				key, err := gitops.ReadSSHKey(sshPath)
				if err != nil {
					m.err = err
					return
				}
				cfg.SSHPrivateKey = key
				cfg.SSHPrivateKeyPath = sshPath
			default:
				cfg.SSHPrivateKey = ""
				cfg.SSHPrivateKeyPath = ""
			}
			err := m.repo.SetMailAuthConfig(cfg, true)
			if err != nil {
				m.err = err
			}
		}
	}
	saveAndReturn := func() (tea.Model, tea.Cmd) {
		save()
		m.state = ViewSettings
		return m, nil
	}
	switchEmail := func(direction int) (tea.Model, tea.Cmd) {
		save()
		m.authEmails = m.authEmailCandidates(m.authFields[0].Value())
		if len(m.authEmails) == 0 {
			return m, nil
		}
		current := strings.ToLower(strings.TrimSpace(m.authFields[0].Value()))
		idx := indexOfString(m.authEmails, current)
		if idx < 0 {
			idx = m.authEmail
		}
		m.authEmail = (idx + direction + len(m.authEmails)) % len(m.authEmails)
		m.loadAuthEmail(m.authEmails[m.authEmail])
		return m, nil
	}
	switch {
	case key.Matches(msg, m.keys.Cancel), key.Matches(msg, m.keys.Quit), key.Matches(msg, m.keys.Confirm):
		return saveAndReturn()
	case key.Matches(msg, m.keys.Tab), key.Matches(msg, m.keys.CompleteNext):
		return switchEmail(1)
	case key.Matches(msg, m.keys.ShiftTab), key.Matches(msg, m.keys.CompletePrev):
		return switchEmail(-1)
	case key.Matches(msg, m.keys.Down):
		m.authFields[m.authFocus].Blur()
		m.authFocus = (m.authFocus + 1) % len(m.authFields)
		m.authFields[m.authFocus].Focus()
		return m, nil
	case key.Matches(msg, m.keys.Up):
		m.authFields[m.authFocus].Blur()
		m.authFocus = (m.authFocus + len(m.authFields) - 1) % len(m.authFields)
		m.authFields[m.authFocus].Focus()
		return m, nil
	}
	m.authFields[m.authFocus], cmd = m.authFields[m.authFocus].Update(msg)
	return m, cmd
}

func normalizedGraphOrder(order gitops.GraphOrder) gitops.GraphOrder {
	normalized, err := gitops.ParseGraphOrder(string(order))
	if err != nil {
		return gitops.DefaultGraphOrder()
	}
	return normalized
}

func (m *Model) cycleOverviewMode() {
	switch {
	case !m.options.disablesGraph():
		m.options.PlainView = true
	case m.options.PlainView:
		m.options.PlainView = false
		m.options.CleanView = true
	default:
		m.options.CleanView = false
		if err := m.ensureGraphLoaded(); err != nil {
			m.err = err
		}
	}
}

func (m *Model) cycleGraphOrder() {
	m.options.GraphOrder = m.options.GraphOrder.Next()
	m.graph = &gitops.Graph{}
	if !m.options.disablesGraph() {
		if err := m.ensureGraphLoaded(); err != nil {
			m.err = err
		}
	}
}

func (m *Model) ensureGraphLoaded() error {
	if m.graph != nil && len(m.graph.Rows) > 0 {
		return nil
	}

	commits, graph, err := loadCommits(m.repo, m.currentBranch, m.options)
	if err != nil {
		return err
	}
	preserveLineStats(commits, m.commits)
	m.commits = commits
	m.authorHistory = commits
	m.graph = graph
	m.list.SetItems(commitListItems(commits))
	return nil
}

func (m Model) renderSettingsView() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render("Settings"))
	b.WriteString("\n\n")

	rows := []struct {
		label string
		value string
	}{
		{label: "Overview", value: m.overviewModeLabel()},
		{label: "Graph order", value: m.options.GraphOrder.Label()},
		{label: "Timezone offsets", value: settingEnabledLabel(m.options.ShowTimezone)},
		{label: "Author emails", value: settingEnabledLabel(m.options.ShowEmail)},
		{label: "Line diffs", value: settingEnabledLabel(m.options.showsLineDiffs())},
		{label: "Unsigned commits", value: allowUnsignedLabel(m.options.AllowUnsigned)},
		{label: "Auth keys", value: m.authKeysSummary()},
	}

	for i, row := range rows {
		prefix := "  "
		labelStyleToUse := labelStyle
		valueStyle := statusStyle
		if i == m.settingsIndex {
			prefix = "> "
			labelStyleToUse = labelStyle.Background(lipgloss.Color("237"))
			valueStyle = statusStyle.Background(lipgloss.Color("237"))
		}
		b.WriteString(prefix)
		b.WriteString(labelStyleToUse.Render(row.label))
		b.WriteString(": ")
		b.WriteString(valueStyle.Render(row.value))
		b.WriteString("\n")
	}

	b.WriteString("\n")
	b.WriteString(renderFooter([]footerAction{
		{key: "enter/space", label: "toggle"},
		{key: "s/esc/q", label: "close"},
	}, m.width))
	return b.String()
}

func allowUnsignedLabel(allow bool) string {
	if allow {
		return "allowed when an author has no signing key"
	}
	return "refused while commit.gpgsign is on"
}

func (m Model) authKeysSummary() string {
	email := m.defaultAuthEmail()
	if email == "" {
		return "global credentials"
	}
	cfg, err := m.repo.GetMailAuthConfig(email)
	if err != nil {
		return email
	}
	parts := []string{email}
	if cfg.GitHubToken != "" {
		parts = append(parts, "GitHub "+maskedSecret(cfg.GitHubToken))
	}
	if cfg.GitLabToken != "" {
		parts = append(parts, "GitLab "+maskedSecret(cfg.GitLabToken))
	}
	if cfg.GPGFingerprint != "" {
		parts = append(parts, "GPG "+cfg.GPGFingerprint)
	} else if cfg.GPGKey != "" {
		parts = append(parts, "GPG "+cfg.GPGKey)
	}
	if cfg.SSHPrivateKey != "" {
		parts = append(parts, "SSH set")
	}
	return strings.Join(parts, ", ")
}

func maskedSecret(value string) string {
	if value == "" {
		return "unset"
	}
	if len(value) <= 4 {
		return "****"
	}
	return "****" + value[len(value)-4:]
}

func (m Model) renderAuthSettingsView() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render("Auth Keys"))
	b.WriteString("\n\n")
	labels := []string{"Email", "GitHub token", "GitLab token", "GPG private key path", "SSH private key path"}
	for i, field := range m.authFields {
		b.WriteString(labelStyle.Render(labels[i]))
		b.WriteString("\n")
		b.WriteString(field.View())
		b.WriteString("\n\n")
	}
	b.WriteString(statusStyle.Render("Saved to global git config for this email. Stored key material is not shown."))
	b.WriteString("\n\n")
	b.WriteString(renderFooter([]footerAction{
		{key: "↑/↓", label: "field"},
		{key: "tab", label: "mail"},
		{key: "shift+tab", label: "prev mail"},
		{key: "enter/esc/q", label: "save"},
	}, m.width))
	return b.String()
}

func (m Model) overviewModeLabel() string {
	switch {
	case m.options.CleanView:
		return "clean"
	case m.options.PlainView:
		return "plain"
	default:
		return "graph"
	}
}

func settingEnabledLabel(enabled bool) string {
	if enabled {
		return "on"
	}
	return "off"
}
