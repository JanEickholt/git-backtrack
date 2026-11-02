package gitops

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestMain isolates every test from the developer's real git config (for
// example a global commit.gpgsign=true), so results do not depend on the
// machine running them.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "git-backtrack-test-home-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("HOME", home)
	os.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	os.Unsetenv("GIT_CONFIG_GLOBAL")
	os.Setenv("GIT_AUTHOR_NAME", "Test User")
	os.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	os.Setenv("GIT_COMMITTER_NAME", "Test User")
	os.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}
