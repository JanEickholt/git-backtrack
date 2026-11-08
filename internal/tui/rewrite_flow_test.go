package tui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/go-git/go-git/v5/plumbing"

	"github.com/Jan/git-backtrack/internal/gitops"
)

func foldOps(m Model) map[string]gitops.ForgeOperation {
	ops := make(map[string]gitops.ForgeOperation, len(m.editQueue))
	for _, change := range m.editQueue {
		ops[change.OriginalHash.String()[:1]] = change.Operation
	}
	return ops
}

func testCommits(prefixes ...string) []gitops.CommitInfo {
	commits := make([]gitops.CommitInfo, len(prefixes))
	for i, prefix := range prefixes {
		commits[i] = gitops.CommitInfo{Hash: plumbing.NewHash(strings.Repeat(prefix, 40))}
	}
	return commits
}

// No fold may keep a member that carries another operation: the engine
// refuses such groups, so every toggle that touches a member dissolves it.
func TestTogglesDissolveFoldsTheyTouch(t *testing.T) {
	commits := testCommits("a", "b", "c")
	a, b, c := commits[0], commits[1], commits[2]

	m := Model{}
	m.toggleCombineForCommits([]gitops.CommitInfo{a, b, c}, a.Hash)
	m.toggleDropForCommits([]gitops.CommitInfo{b})
	if ops := foldOps(m); len(ops) != 1 || ops["b"] != gitops.ForgeDrop {
		t.Fatalf("after dropping a fold member: %v, want only b dropped", ops)
	}

	m = Model{}
	m.toggleCombineForCommits([]gitops.CommitInfo{a, b}, a.Hash)
	m.toggleCombineForCommits([]gitops.CommitInfo{b, c}, c.Hash)
	if ops := foldOps(m); len(ops) != 2 || ops["b"] != gitops.ForgeCombine || ops["c"] != gitops.ForgeCombine {
		t.Fatalf("overlapping fold: %v, want only b and c folded", ops)
	}
	if change := m.editMap[b.Hash.String()]; len(change.CombineGroup) != 2 || change.CombineAnchor != c.Hash {
		t.Fatalf("b carries group %v anchor %s, want the new fold", change.CombineGroup, change.CombineAnchor)
	}
	if _, stale := m.editMap[a.Hash.String()]; stale {
		t.Fatal("a still folds into a dissolved group")
	}
}

// Editing a fold's anchor edits the folded commit; editing another member
// still dissolves the fold.
func TestEditingFoldAnchorKeepsTheFold(t *testing.T) {
	commits := testCommits("a", "b")
	for i := range commits {
		commits[i].AuthorName, commits[i].AuthorEmail, commits[i].Message = "Jan", "jan@example.com", "old"
		commits[i].AuthorDate = time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	}
	m := Model{keys: defaultKeyMap(), commits: commits, selectedCommits: map[string]bool{}, completeIdx: noCompletionIndex}
	m.toggleCombineForCommits(commits, commits[0].Hash)
	edit := func(m Model, index int, message string) Model {
		m.state = ViewEdit
		m.editingCommit = &m.commits[index]
		m.initEditFields()
		m.focusField = Date
		m.messageField.SetValue(message)
		updated, _ := m.handleEditKey(tea.KeyMsg{Type: tea.KeyEnter})
		return updated.(Model)
	}

	m = edit(m, 0, "combined")
	anchor := m.editMap[commits[0].Hash.String()]
	if ops := foldOps(m); len(ops) != 2 || anchor == nil || anchor.Operation != gitops.ForgeCombine || anchor.NewMessage != "combined" {
		t.Fatalf("after editing the anchor: ops %v anchor %+v, want the fold kept with the new message", ops, anchor)
	}
	m = edit(m, 1, "solo")
	if ops := foldOps(m); len(ops) != 1 || ops["b"] != gitops.ForgeEdit {
		t.Fatalf("after editing another member: %v, want the fold dissolved and b edited", ops)
	}
}

func repoModel(t *testing.T, script ...[]string) (Model, string) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q", "-b", "main")
	for _, step := range script {
		if step[0] == "write" {
			if err := os.WriteFile(filepath.Join(dir, step[1]), []byte(step[2]), 0644); err != nil {
				t.Fatal(err)
			}
			run("add", step[1])
			run("commit", "-q", "-m", step[3])
			continue
		}
		run(step...)
	}
	repo, err := gitops.Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	m := NewModelWithOptions(repo, Options{PlainView: true})
	return m, dir
}

func commitBySubject(t *testing.T, m Model, subject string) gitops.CommitInfo {
	t.Helper()
	for _, commit := range m.commits {
		if strings.TrimSpace(commit.Message) == subject {
			return commit
		}
	}
	t.Fatalf("no commit %q", subject)
	return gitops.CommitInfo{}
}

func TestConfirmScreenShowsConflictAndRefusesToApply(t *testing.T) {
	m, dir := repoModel(t,
		[]string{"write", "f.txt", "1\n", "one"},
		[]string{"write", "f.txt", "2\n", "two"},
		[]string{"write", "f.txt", "3\n", "three"},
	)
	m.setChange(gitops.ForgeChange{OriginalHash: commitBySubject(t, m, "two").Hash, Operation: gitops.ForgeDrop})
	headBefore := m.commits[0].Hash

	updated, _ := m.handleListKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	m = updated.(Model)
	if m.state != ViewConfirm || m.planErr == nil {
		t.Fatalf("state %v planErr %v, want confirm screen with a plan error", m.state, m.planErr)
	}
	if view := m.renderConfirmView(); !strings.Contains(view, "cannot be applied") || !strings.Contains(view, "f.txt") {
		t.Fatalf("confirm view does not explain the conflict:\n%s", view)
	}
	updated, _ = m.handleConfirmKey(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.state != ViewConfirm {
		t.Fatalf("enter on a refused plan moved to state %v", m.state)
	}
	out, _ := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if strings.TrimSpace(string(out)) != headBefore.String() {
		t.Fatal("HEAD moved although the plan was refused")
	}
}

func TestConfirmAppliesThePlannedRewrite(t *testing.T) {
	m, dir := repoModel(t,
		[]string{"write", "a.txt", "a\n", "a"},
		[]string{"write", "b.txt", "b\n", "b"},
		[]string{"write", "c.txt", "c\n", "c"},
	)
	m.setChange(gitops.ForgeChange{OriginalHash: commitBySubject(t, m, "b").Hash, Operation: gitops.ForgeDrop})

	updated, _ := m.handleListKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	m = updated.(Model)
	if m.planErr != nil || m.plan == nil || m.plan.Rewritten() != 2 {
		t.Fatalf("plan %v err %v, want 2 rewritten commits", m.plan, m.planErr)
	}
	updated, _ = m.handleConfirmKey(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.err != nil || m.result == nil || m.result.BackupRef == "" {
		t.Fatalf("apply err %v result %+v, want success with a backup", m.err, m.result)
	}
	out, _ := exec.Command("git", "-C", dir, "log", "--format=%s").Output()
	if subjects := strings.Join(strings.Fields(string(out)), " "); subjects != "c a" {
		t.Fatalf("log = %q, want c a", subjects)
	}
}

// Restoring from the TUI shows every branch move first and only acts on a
// second confirmation; the restore itself can be undone.
func TestRestoreReviewsMovesBeforeApplying(t *testing.T) {
	m, dir := repoModel(t,
		[]string{"write", "a.txt", "a\n", "a"},
		[]string{"write", "b.txt", "b\n", "b"},
	)
	m.setChange(gitops.ForgeChange{OriginalHash: commitBySubject(t, m, "a").Hash, Operation: gitops.ForgeEdit, NewMessage: "a2"})
	updated, _ := m.handleListKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	m = updated.(Model)
	updated, _ = m.handleConfirmKey(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	rewritten, _ := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()

	// R opens the backups from the commit list, as its footer says.
	m.state = ViewList
	updated, _ = m.handleListKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'R'}})
	m = updated.(Model)
	if m.state != ViewBackupRestore {
		t.Fatalf("R in the commit list moved to state %v, want the backup list", m.state)
	}
	updated, _ = m.handleBackupRestoreKey(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.restorePlan == nil || len(m.restorePlan.Moves) != 1 {
		t.Fatalf("restore plan = %+v, want one move to review", m.restorePlan)
	}
	if view := m.renderBackupRestoreView(); !strings.Contains(view, "main:") || !strings.Contains(view, "can be undone") {
		t.Fatalf("confirm view does not list the move:\n%s", view)
	}
	if now, _ := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output(); string(now) != string(rewritten) {
		t.Fatal("reviewing the restore already moved HEAD")
	}

	updated, _ = m.handleBackupRestoreKey(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	out, _ := exec.Command("git", "-C", dir, "log", "--format=%s").Output()
	if subjects := strings.Join(strings.Fields(string(out)), " "); subjects != "b a" || !strings.Contains(m.revertStatus, "undo with backup") {
		t.Fatalf("after restore: log %q status %q, want b a and an undo hint", subjects, m.revertStatus)
	}
}

// With unsigned commits allowed in the settings, a rewrite whose author has
// no key goes through and the result screen names the unsigned commits.
func TestAllowUnsignedSettingLetsKeylessRewritesThrough(t *testing.T) {
	m, dir := repoModel(t,
		[]string{"write", "a.txt", "a\n", "a"},
		[]string{"write", "b.txt", "b\n", "b"},
		[]string{"config", "commit.gpgsign", "true"},
		[]string{"config", "user.signingkey", "0000000000000000"},
		[]string{"config", "user.email", "someone-else@example.com"},
	)
	m.setChange(gitops.ForgeChange{OriginalHash: commitBySubject(t, m, "b").Hash, Operation: gitops.ForgeEdit, NewMessage: "b2"})

	apply := func(m Model) Model {
		updated, _ := m.handleListKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
		updated, _ = updated.(Model).handleConfirmKey(tea.KeyMsg{Type: tea.KeyEnter})
		return updated.(Model)
	}
	if refused := apply(m); refused.err == nil {
		t.Fatal("rewrite without a key for the author succeeded although signing is required")
	}

	m.settingsIndex = int(SettingAllowUnsigned)
	m.toggleSetting(SettingAllowUnsigned)
	m.err = nil
	m.state = ViewList
	m = apply(m)
	if m.err != nil || m.result == nil || len(m.result.Unsigned) != 1 {
		t.Fatalf("err %v result %+v, want one commit left unsigned", m.err, m.result)
	}
	if view := m.renderResultView(); !strings.Contains(view, "Left unsigned") {
		t.Fatalf("result view does not name the unsigned commit:\n%s", view)
	}
	out, _ := exec.Command("git", "-C", dir, "log", "-1", "--format=%s %G?").Output()
	if got := strings.TrimSpace(string(out)); got != "b2 N" {
		t.Fatalf("head = %q, want the unsigned rewrite b2 N", got)
	}
}

// The batch screen applies its fields to every selected commit on top of
// their queued changes, and refuses input it cannot apply as typed.
func TestBatchEditAppliesOrRefusesInput(t *testing.T) {
	when := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	commits := testCommits("a", "b", "c")
	for i := range commits {
		commits[i].AuthorName, commits[i].AuthorEmail, commits[i].AuthorDate = "Jan", "jan@example.com", when
	}
	batch := func(m Model, values ...string) Model {
		m.state = ViewBatchEdit
		m.initBatchFields()
		for i, value := range values {
			m.batchFields[i].SetValue(value)
		}
		updated, _ := m.applyBatchChanges()
		return updated.(Model)
	}
	newModel := func() Model {
		m := Model{keys: defaultKeyMap(), commits: commits, selectedCommits: map[string]bool{}, completeIdx: noCompletionIndex}
		m.toggleDropForCommits([]gitops.CommitInfo{commits[2]})
		m.selectedCommits[commits[0].Hash.String()] = true
		m.selectedCommits[commits[2].Hash.String()] = true
		return m
	}

	for _, values := range [][]string{{"", "", "+2 hours later"}, {"Bad <Name>"}, {"", "", "", "", "soon"}, {"", "", "", "", "", "1x"}} {
		m := batch(newModel(), values...)
		if m.state != ViewBatchEdit || m.batchErr == "" || len(m.editQueue) != 1 {
			t.Fatalf("%q: state %v err %q queue %+v, want the batch screen to stay open with an error", values, m.state, m.batchErr, m.editQueue)
		}
		if !strings.Contains(m.renderBatchEditView(), "Cannot apply") {
			t.Fatalf("%q: batch view does not show the error", values)
		}
	}

	m := batch(newModel(), "New Name", "", "+2h", "new message")
	edited := m.editMap[commits[0].Hash.String()]
	if m.state != ViewList || edited == nil || edited.NewAuthor == nil || *edited.NewAuthor != (gitops.AuthorInfo{Name: "New Name", Email: "jan@example.com"}) ||
		edited.NewDate == nil || !edited.NewDate.Equal(when.Add(2*time.Hour)) || edited.NewMessage != "new message" {
		t.Fatalf("state %v edited %+v, want the author, a 2h later date and the message", m.state, edited)
	}
	if dropped := m.editMap[commits[2].Hash.String()]; dropped == nil || dropped.Operation != gitops.ForgeDrop {
		t.Fatalf("the dropped commit became %+v, want it still dropped", dropped)
	}
	if _, touched := m.editMap[commits[1].Hash.String()]; touched {
		t.Fatal("an unselected commit was changed")
	}
}
