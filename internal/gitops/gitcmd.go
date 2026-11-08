package gitops

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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

// execGit runs git in dir and returns stdout. env nil means os.Environ().
func execGit(dir string, stdin io.Reader, env []string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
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
	inside, err := r.gitOutput("rev-parse", "--is-inside-work-tree")
	return err != nil || strings.TrimSpace(inside) != "true"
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
// waiting in this worktree that rewriting branch would interfere with: any of
// them while branch is checked out here, and a rebase of branch (which runs
// on a detached HEAD and moves branch when it finishes). It returns "" when
// there is none.
func (hr *HistoryRewriter) operationInProgress(branch, headBranch plumbing.ReferenceName) (string, error) {
	if hr.repo.isBare() {
		return "", nil
	}
	args := []string{"rev-parse"}
	for _, op := range worktreeOperations {
		args = append(args, "--git-path", op.path)
	}
	out, err := hr.gitOutput(hr.repo.path, args...)
	if err != nil {
		return "", fmt.Errorf("locate worktree state: %w", err)
	}
	paths := strings.Split(strings.TrimSpace(out), "\n")
	for i, op := range worktreeOperations {
		if i >= len(paths) {
			break
		}
		path := paths[i]
		if !filepath.IsAbs(path) {
			path = filepath.Join(hr.repo.path, path)
		}
		if _, err := os.Stat(path); err != nil {
			continue
		}
		if branch == headBranch {
			return op.name, nil
		}
		if op.name == "rebase" {
			if headName, err := os.ReadFile(filepath.Join(path, "head-name")); err == nil && strings.TrimSpace(string(headName)) == branch.String() {
				return op.name, nil
			}
		}
	}
	return "", nil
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
