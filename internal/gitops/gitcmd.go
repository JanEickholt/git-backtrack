package gitops

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
)

func (hr *HistoryRewriter) runGit(dir string, args ...string) error {
	return hr.runGitEnv(dir, os.Environ(), args...)
}

func (hr *HistoryRewriter) runGitEnv(dir string, env []string, args ...string) error {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	if err != nil {
		text := strings.TrimSpace(string(output))
		if text == "" {
			return err
		}
		return fmt.Errorf("git %s: %s: %w", strings.Join(args, " "), text, err)
	}
	return nil
}

func (hr *HistoryRewriter) gitOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = os.Environ()
	output, err := cmd.CombinedOutput()
	if err != nil {
		text := strings.TrimSpace(string(output))
		if text == "" {
			return "", err
		}
		return "", fmt.Errorf("git %s: %s: %w", strings.Join(args, " "), text, err)
	}
	return string(output), nil
}

// syncWorktree moves the index and working tree of the main checkout from the
// tree of commit from to the tree of commit to, like `git checkout` would.
// Uncommitted changes that do not conflict are kept; conflicting ones make it
// fail without touching anything. Bare repositories are skipped.
func (hr *HistoryRewriter) syncWorktree(from, to plumbing.Hash) error {
	if from == to {
		return nil
	}
	inside, err := hr.gitOutput(hr.repo.path, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(inside) != "true" {
		return nil
	}
	if err := hr.runGit(hr.repo.path, "read-tree", "-m", "-u", from.String(), to.String()); err != nil {
		return fmt.Errorf("working tree has uncommitted changes that conflict with the new history; commit or stash them first: %w", err)
	}
	return nil
}
