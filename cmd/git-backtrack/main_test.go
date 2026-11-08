package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "git-backtrack-main-test-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("HOME", home)
	os.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	os.Unsetenv("GIT_CONFIG_GLOBAL")
	for _, role := range []string{"AUTHOR", "COMMITTER"} {
		os.Setenv("GIT_"+role+"_NAME", "Test User")
		os.Setenv("GIT_"+role+"_EMAIL", "test@example.com")
	}
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "first"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
	}
	return dir
}

func runMain(args ...string) (status int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	status = run(args, &out, &errOut)
	return status, out.String(), errOut.String()
}

// Every invocation that does not start the TUI ends with a status that says
// what happened: 0 done, 1 failed, 2 invalid invocation.
func TestRunExitStatuses(t *testing.T) {
	dir := initRepo(t)
	for _, tc := range []struct {
		args           []string
		status         int
		stdout, stderr string
	}{
		{[]string{"--version"}, 0, "git-backtrack dev", ""},
		{[]string{"-h"}, 0, "", "-graph-order"},
		{[]string{"--bogus"}, 2, "", "flag provided but not defined"},
		{[]string{"--path", dir, "stray"}, 2, "", `unexpected argument "stray"`},
		{[]string{"--graph-order", "sideways"}, 2, "", `invalid graph order "sideways"`},
		{[]string{"--path", t.TempDir(), "--debug"}, 1, "", "Error opening repository"},
		{[]string{"--path", dir, "--debug"}, 0, "Found 1 commits", ""},
		{[]string{"lsit"}, 2, `"unknown_command"`, ""},
		{[]string{"list", "--path", dir, "--compact"}, 0, `"subject":"first"`, ""},
		{[]string{"auth", "frobnicate"}, 2, "", "unknown auth command"},
		{[]string{"auth", "set", "--path", dir, "--local", "--email", "a@example.com", "ghp_forgotflag"}, 2, "", `unexpected argument "ghp_forgotflag"`},
		{[]string{"auth", "set", "--path", dir, "--local", "--email", "a@example.com"}, 2, "", "nothing to store"},
		{[]string{"auth", "get", "-h"}, 0, "", "-show-tokens"},
	} {
		status, stdout, stderr := runMain(tc.args...)
		if status != tc.status || !strings.Contains(stdout, tc.stdout) || !strings.Contains(stderr, tc.stderr) {
			t.Errorf("%v: status %d stdout %q stderr %q, want %d with %q / %q", tc.args, status, stdout, stderr, tc.status, tc.stdout, tc.stderr)
		}
	}
}

// auth stores per-email credentials, shows tokens masked unless asked, and
// removes them again.
func TestAuthStoresShowsAndRemovesCredentials(t *testing.T) {
	dir := initRepo(t)
	if status, stdout, stderr := runMain("auth", "set", "--path", dir, "--local", "--email", "Dev@Example.com", "--github-token", "ghp_secret1234"); status != 0 || !strings.Contains(stdout, "stored local auth config") {
		t.Fatalf("auth set: status %d stdout %q stderr %q", status, stdout, stderr)
	}
	if status, stdout, _ := runMain("auth", "get", "--path", dir, "--email", "dev@example.com"); status != 0 || !strings.Contains(stdout, "github-token: ****1234") || strings.Contains(stdout, "ghp_secret") {
		t.Fatalf("auth get: status %d stdout %q, want the token masked", status, stdout)
	}
	if status, stdout, stderr := runMain("auth", "list", "--path", dir, "--show-tokens"); status != 0 || !strings.Contains(stdout, "ghp_secret1234") || !strings.Contains(stderr, "plaintext") {
		t.Fatalf("auth list --show-tokens: status %d stdout %q stderr %q, want the token and a warning", status, stdout, stderr)
	}
	if status, _, stderr := runMain("auth", "remove", "--path", dir, "--local", "--email", "dev@example.com"); status != 0 {
		t.Fatalf("auth remove: status %d stderr %q", status, stderr)
	}
	if status, _, stderr := runMain("auth", "remove", "--path", dir, "--local", "--email", "dev@example.com"); status != 1 || !strings.Contains(stderr, "no local auth config") {
		t.Fatalf("second auth remove: status %d stderr %q, want 1 and nothing to remove", status, stderr)
	}
}
