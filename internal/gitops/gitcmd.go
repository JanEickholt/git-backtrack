package gitops

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
)

// gitError is returned when a git invocation exits non-zero. Stderr is kept
// out of the parsed stdout so warnings never corrupt machine-readable output.
type gitError struct {
	args   []string
	stderr string
	err    error
}

func (e *gitError) Error() string {
	if e.stderr == "" {
		return fmt.Sprintf("git %s: %v", strings.Join(e.args, " "), e.err)
	}
	return fmt.Sprintf("git %s: %s: %v", strings.Join(e.args, " "), e.stderr, e.err)
}

func (e *gitError) Unwrap() error { return e.err }

// exitCode returns the exit status of a failed git command, or -1 when the
// error is not an exit status (for example git missing from PATH).
func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

// pinnedGitArgs keep user configuration out of the output this package
// parses: log.showSignature prints gpg output into git log, and a
// non-UTF-8 i18n.logOutputEncoding re-encodes messages and names. Replace refs
// are ignored so every command sees the raw objects the rewrite reads and
// writes.
var pinnedGitArgs = []string{"--no-replace-objects", "-c", "log.showSignature=false", "-c", "i18n.logOutputEncoding=UTF-8"}

// execGit runs git in dir and returns stdout. env nil means os.Environ().
func execGit(dir string, stdin io.Reader, env []string, args ...string) (string, error) {
	cmd := exec.Command("git", slices.Concat([]string{"-C", dir}, pinnedGitArgs, args)...)
	if env == nil {
		env = os.Environ()
	}
	cmd.Env = env
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), &gitError{args: args, stderr: strings.TrimSpace(stderr.String()), err: err}
	}
	return stdout.String(), nil
}

func (hr *HistoryRewriter) runGit(dir string, args ...string) error {
	_, err := execGit(dir, nil, nil, args...)
	return err
}

func (hr *HistoryRewriter) gitOutput(dir string, args ...string) (string, error) {
	return execGit(dir, nil, nil, args...)
}

// isBare reports whether the repository has no working tree to keep in sync.
func (r *Repository) isBare() bool {
	return r.layout.worktree == ""
}

// syncWorktree moves the index and working tree of the main checkout from the
// tree of commit from to the tree of commit to, like `git checkout` would.
// Uncommitted changes that do not conflict are kept; conflicting ones make it
// fail without touching anything. Bare repositories are skipped.
func (hr *HistoryRewriter) syncWorktree(from, to plumbing.Hash) error {
	if from == to || hr.repo.isBare() {
		return nil
	}
	// Stale stat data (touched but unchanged files) would otherwise make
	// read-tree report spurious "not uptodate" conflicts.
	_ = hr.runGit(hr.repo.path, "update-index", "-q", "--refresh")
	if err := hr.runGit(hr.repo.path, "read-tree", "-m", "-u", from.String(), to.String()); err != nil {
		return fmt.Errorf("working tree has uncommitted changes that conflict with the new history; commit or stash them first: %w", err)
	}
	return nil
}

// worktreeOperations are the state files git keeps in a worktree's git dir
// while a multi-step command waits for the user.
var worktreeOperations = []struct{ path, name string }{
	{"MERGE_HEAD", "merge"},
	{"CHERRY_PICK_HEAD", "cherry-pick"},
	{"REVERT_HEAD", "revert"},
	{"rebase-merge", "rebase"},
	{"rebase-apply", "rebase"},
	{"BISECT_LOG", "bisect"},
}

// operationInProgress names a merge, cherry-pick, revert, rebase or bisect
// that rewriting branch would interfere with, and the worktree it waits in:
// any of them in this worktree while branch is checked out here, and a rebase
// or bisect of branch in any worktree (both run on a detached HEAD and return
// to branch when they finish). It returns "" when there is none.
func (hr *HistoryRewriter) operationInProgress(branch, headBranch plumbing.ReferenceName) (operation, worktree string) {
	layout := hr.repo.layout
	if branch == headBranch {
		for _, op := range worktreeOperations {
			if _, err := os.Stat(filepath.Join(layout.gitDir, op.path)); err == nil {
				return op.name, "this worktree"
			}
		}
	}
	for _, dir := range layout.worktreeGitDirs() {
		for _, state := range []string{"rebase-merge", "rebase-apply"} {
			if readTrimmed(filepath.Join(dir, state, "head-name")) == branch.String() {
				return "rebase", layout.describeWorktree(dir)
			}
		}
		if readTrimmed(filepath.Join(dir, "BISECT_START")) == branch.Short() {
			return "bisect", layout.describeWorktree(dir)
		}
	}
	return "", ""
}

// worktreeGitDirs lists the git directory of every worktree: the common
// directory for the main one, worktrees/<name> below it for linked ones.
func (l repoLayout) worktreeGitDirs() []string {
	dirs := []string{l.commonDir}
	linked := filepath.Join(l.commonDir, "worktrees")
	entries, _ := os.ReadDir(linked)
	for _, entry := range entries {
		if entry.IsDir() {
			dirs = append(dirs, filepath.Join(linked, entry.Name()))
		}
	}
	return dirs
}

func (l repoLayout) describeWorktree(gitDir string) string {
	switch {
	case gitDir == l.gitDir:
		return "this worktree"
	case gitDir == l.commonDir:
		return "the main worktree"
	}
	if link := readTrimmed(filepath.Join(gitDir, "gitdir")); link != "" {
		return "worktree " + filepath.Dir(link)
	}
	return "worktree " + filepath.Base(gitDir)
}

// readTrimmed returns a small state file without surrounding whitespace, or
// "" when it cannot be read.
func readTrimmed(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// refUpdate moves one ref from Old to New. A zero New deletes the ref; a zero
// Old requires the ref not to exist yet.
type refUpdate struct {
	Name plumbing.ReferenceName
	New  plumbing.Hash
	Old  plumbing.Hash
}

// updateRefs applies all updates in one atomic `git update-ref --stdin`
// transaction: every ref is compared against its expected old value, the
// reflog records message, and either all refs move or none do.
func (hr *HistoryRewriter) updateRefs(updates []refUpdate, message string) error {
	if len(updates) == 0 {
		return nil
	}
	var script strings.Builder
	script.WriteString("start\n")
	for _, update := range updates {
		fmt.Fprintf(&script, "update %s %s %s\n", update.Name, update.New, update.Old)
	}
	script.WriteString("prepare\ncommit\n")
	if _, err := execGit(hr.repo.path, strings.NewReader(script.String()), nil, "update-ref", "-m", message, "--stdin"); err != nil {
		return fmt.Errorf("update refs: %w", err)
	}
	return hr.repo.Reload()
}
