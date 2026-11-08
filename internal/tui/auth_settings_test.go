package tui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Jan/git-backtrack/internal/gitops"
)

// Saving the auth screen without touching its key fields must keep keys set
// with `auth set` (a keyring key id, an imported SSH key), which those path
// fields cannot show.
func TestAuthScreenKeepsKeysItCannotShow(t *testing.T) {
	m, _ := repoModel(t, []string{"write", "a.txt", "a\n", "a"})
	const email = "keyring@example.com"
	if err := m.repo.SetMailAuthConfig(gitops.MailAuthConfig{Email: email, GPGKey: "ABCDEF0123456789", SSHPrivateKey: "ssh-key-material"}, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.repo.RemoveMailAuthConfig(email, true) })

	m.initAuthFields()
	m.loadAuthEmail(email)
	m.authFields[1].SetValue("new-github-token")
	updated, _ := m.handleAuthSettingsKey(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.err != nil {
		t.Fatalf("save failed: %v", m.err)
	}

	cfg, err := m.repo.GetGlobalMailAuthConfig(email)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GitHubToken != "new-github-token" || cfg.GPGKey != "ABCDEF0123456789" || cfg.SSHPrivateKey != "ssh-key-material" {
		t.Fatalf("after save: token %q gpg key %q ssh key %q, want the new token and both keys kept", cfg.GitHubToken, cfg.GPGKey, cfg.SSHPrivateKey)
	}
}
