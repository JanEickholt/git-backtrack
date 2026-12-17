package gitops

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
)

// setupTestGPG creates a throwaway keyring with one passphrase-less signing
// key and points GNUPGHOME at it. Tests skip when gpg is unavailable.
func setupTestGPG(t *testing.T, uids ...string) string {
	t.Helper()
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg not installed")
	}
	home, err := os.MkdirTemp("", "gbt-gpg-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GNUPGHOME", home)
	t.Cleanup(func() {
		kill := exec.Command("gpgconf", "--kill", "gpg-agent")
		kill.Env = append(os.Environ(), "GNUPGHOME="+home)
		_ = kill.Run()
		os.RemoveAll(home)
	})
	gen := exec.Command("gpg", "--batch", "--passphrase", "", "--quick-gen-key", uids[0], "ed25519", "sign", "never")
	if out, err := gen.CombinedOutput(); err != nil {
		t.Skipf("gpg key generation unavailable: %s: %v", strings.TrimSpace(string(out)), err)
	}
	out, err := exec.Command("gpg", "--with-colons", "--list-secret-keys").Output()
	if err != nil {
		t.Fatalf("list keys: %v", err)
	}
	fpr := parseGPGFingerprint(string(out))
	if fpr == "" {
		t.Fatalf("no fingerprint in:\n%s", out)
	}
	for _, uid := range uids[1:] {
		if out, err := exec.Command("gpg", "--batch", "--passphrase", "", "--quick-add-uid", fpr, uid).CombinedOutput(); err != nil {
			t.Fatalf("add uid: %s: %v", out, err)
		}
	}
	return fpr
}

// commitAs commits a new file authored and committed by email.
func commitAs(t *testing.T, dir, name, email string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitOutput(t, dir, "add", name)
	cmd := exec.Command("git", "-C", dir, "-c", "commit.gpgsign=false", "commit", "-m", name)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_EMAIL="+email, "GIT_COMMITTER_EMAIL="+email)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %s: %v", out, err)
	}
}

func signatureStatus(t *testing.T, dir string, rev string) string {
	t.Helper()
	return strings.TrimSpace(gitOutput(t, dir, "log", "-1", "--format=%G?", rev))
}

func assertAllSigned(t *testing.T, dir string, revRange string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(gitOutput(t, dir, "log", "--format=%h %G? %s", revRange)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || (fields[1] != "G" && fields[1] != "U") {
			t.Fatalf("unsigned or bad signature in %s:\n%s", revRange, gitOutput(t, dir, "log", "--format=%h %G? %ae %s", revRange))
		}
	}
}

// Regression: with commit.gpgsign=true and user.signingkey set, rewritten
// commits (edited, replayed, folded and recreated descendants) must carry a
// valid GPG signature instead of silently coming out unsigned.
func TestRewriteSignsWithDefaultGPGKey(t *testing.T) {
	fpr := setupTestGPG(t, "Test User <test@example.com>", "Alt Me <alt@example.com>")

	for _, tc := range []struct {
		name   string
		author string
		ops    func(hashes []string) []ForgeChange
	}{
		{"edit identity email", "test@example.com", func(h []string) []ForgeChange {
			d := mustParseTime(t, "2024-03-01T10:00:00Z")
			return []ForgeChange{{OriginalHash: plumbing.NewHash(h[1]), Operation: ForgeEdit, NewDate: &d}}
		}},
		{"edit key uid email", "alt@example.com", func(h []string) []ForgeChange {
			return []ForgeChange{{OriginalHash: plumbing.NewHash(h[1]), Operation: ForgeEdit, NewMessage: "changed\n"}}
		}},
		{"drop", "test@example.com", func(h []string) []ForgeChange {
			return []ForgeChange{{OriginalHash: plumbing.NewHash(h[1]), Operation: ForgeDrop}}
		}},
		{"fold", "test@example.com", func(h []string) []ForgeChange {
			group := []plumbing.Hash{plumbing.NewHash(h[1]), plumbing.NewHash(h[2])}
			return []ForgeChange{
				{OriginalHash: group[0], Operation: ForgeCombine, CombineGroup: group, CombineAnchor: group[1]},
				{OriginalHash: group[1], Operation: ForgeCombine, CombineGroup: group, CombineAnchor: group[1]},
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := initGitRepo(t)
			for _, name := range []string{"a", "b", "c", "d"} {
				commitAs(t, dir, name+".txt", tc.author)
			}
			gitOutput(t, dir, "config", "user.email", "test@example.com")
			gitOutput(t, dir, "config", "user.signingkey", fpr)
			gitOutput(t, dir, "config", "commit.gpgsign", "true")
			hashes := strings.Fields(gitOutput(t, dir, "log", "--reverse", "--format=%H"))

			repo, err := Open(dir)
			if err != nil {
				t.Fatalf("open repo: %v", err)
			}
			result, err := NewHistoryRewriter(repo).ApplyChanges(tc.ops(hashes))
			if err != nil {
				t.Fatalf("apply changes: %v", err)
			}
			if len(result.Unsigned) != 0 {
				t.Fatalf("unexpected unsigned commits: %v", result.Unsigned)
			}
			assertAllSigned(t, dir, hashes[0]+"..HEAD")
			if result.NewHead.String() != strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD")) {
				t.Fatalf("NewHead %s does not match HEAD", result.NewHead)
			}
		})
	}
}

// A per-email key from `auth set --gpg-key` signs that author's commits even
// though the email is not user.email.
func TestRewriteSignsWithPerEmailGPGKey(t *testing.T) {
	fpr := setupTestGPG(t, "Other <other@example.com>")
	dir := initGitRepo(t)
	commitAs(t, dir, "a.txt", "other@example.com")
	commitAs(t, dir, "b.txt", "other@example.com")
	gitOutput(t, dir, "config", "user.email", "me@example.com")
	gitOutput(t, dir, "config", "commit.gpgsign", "true")

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	if err := repo.SetMailAuthConfig(MailAuthConfig{Email: "other@example.com", GPGKey: fpr}, false); err != nil {
		t.Fatalf("set mail auth: %v", err)
	}
	head := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	if _, err := NewHistoryRewriter(repo).ApplyChanges([]ForgeChange{{OriginalHash: plumbing.NewHash(head), Operation: ForgeEdit, NewMessage: "b2\n"}}); err != nil {
		t.Fatalf("apply changes: %v", err)
	}
	if got := signatureStatus(t, dir, "HEAD"); got != "G" && got != "U" {
		t.Fatalf("signature status = %q, want signed", got)
	}
}

// When the configured key cannot sign, the rewrite fails with a
// SigningError and no ref moves (the backup stays the only copy needed).
func TestRewriteFailsLoudlyWhenGPGCannotSign(t *testing.T) {
	setupTestGPG(t, "Test User <test@example.com>")
	for _, op := range []ForgeOperation{ForgeEdit, ForgeDrop} {
		dir := initGitRepo(t)
		commitFile(t, dir, "a.txt", "a\n", "a")
		commitFile(t, dir, "b.txt", "b\n", "b")
		commitFile(t, dir, "c.txt", "c\n", "c")
		gitOutput(t, dir, "config", "user.email", "test@example.com")
		gitOutput(t, dir, "config", "user.signingkey", "0000000000000000DEADBEEF")
		gitOutput(t, dir, "config", "commit.gpgsign", "true")
		head := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
		target := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD~1"))

		repo, err := Open(dir)
		if err != nil {
			t.Fatalf("open repo: %v", err)
		}
		change := ForgeChange{OriginalHash: plumbing.NewHash(target), Operation: op}
		if op == ForgeEdit {
			change.NewMessage = "changed\n"
		}
		_, err = NewHistoryRewriter(repo).ApplyChanges([]ForgeChange{change})
		var sigErr *SigningError
		if !errors.As(err, &sigErr) {
			t.Fatalf("op %v: expected SigningError, got %v", op, err)
		}
		if now := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD")); now != head {
			t.Fatalf("op %v: HEAD moved from %s to %s", op, head, now)
		}
	}
}

// Commits by another of the user's emails that the default key had already
// signed keep being signed with it (mirrors what git did originally), but
// changing such a commit's author to a stranger must not attach the key.
func TestRewriteResignsCommitsAlreadySignedByDefaultKey(t *testing.T) {
	fpr := setupTestGPG(t, "Test User <test@example.com>")
	dir := initGitRepo(t)
	gitOutput(t, dir, "config", "user.email", "test@example.com")
	gitOutput(t, dir, "config", "user.signingkey", fpr)
	commitAs(t, dir, "a.txt", "test@example.com")
	commitAs(t, dir, "b.txt", "test@example.com")
	// c.txt: other email, signed by the default key just like git would.
	if err := os.WriteFile(filepath.Join(dir, "c.txt"), []byte("c\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitOutput(t, dir, "add", "c.txt")
	cmd := exec.Command("git", "-C", dir, "commit", "-S", "-m", "c")
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_EMAIL=alt@uni.example", "GIT_COMMITTER_EMAIL=alt@uni.example")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("signed commit: %s: %v", out, err)
	}
	gitOutput(t, dir, "config", "commit.gpgsign", "true")
	hashes := strings.Fields(gitOutput(t, dir, "log", "--reverse", "--format=%H"))

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	if _, err := NewHistoryRewriter(repo).ApplyChanges([]ForgeChange{{OriginalHash: plumbing.NewHash(hashes[1]), Operation: ForgeEdit, NewMessage: "b2\n"}}); err != nil {
		t.Fatalf("apply changes: %v", err)
	}
	assertAllSigned(t, dir, hashes[0]+"..HEAD")

	head := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	repo, _ = Open(dir)
	_, err = NewHistoryRewriter(repo).ApplyChanges([]ForgeChange{{OriginalHash: plumbing.NewHash(head), Operation: ForgeEdit, NewAuthor: &AuthorInfo{Name: "Stranger", Email: "stranger@example.com"}}})
	var sigErr *SigningError
	if !errors.As(err, &sigErr) {
		t.Fatalf("author change to stranger: expected SigningError, got %v", err)
	}
}

// Regression: log.showSignature=true printed gpg output into the commit list
// and into the signer's check that a commit already carried the default key's
// signature, and i18n.logOutputEncoding re-encoded listed messages.
func TestUserLogConfigDoesNotChangeParsedOutput(t *testing.T) {
	fpr := setupTestGPG(t, "Test User <test@example.com>")
	dir := initGitRepo(t)
	gitOutput(t, dir, "config", "user.signingkey", fpr)
	commitAs(t, dir, "a.txt", "test@example.com")
	// b.txt: another email, signed by the default key just like git would.
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitOutput(t, dir, "add", "b.txt")
	cmd := exec.Command("git", "-C", dir, "commit", "-S", "-m", "café")
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_EMAIL=alt@uni.example", "GIT_COMMITTER_EMAIL=alt@uni.example")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("signed commit: %s: %v", out, err)
	}
	gitOutput(t, dir, "config", "commit.gpgsign", "true")
	gitOutput(t, dir, "config", "log.showSignature", "true")
	gitOutput(t, dir, "config", "i18n.logOutputEncoding", "ISO-8859-1")
	root := strings.TrimSpace(gitOutput(t, dir, "rev-list", "--max-parents=0", "HEAD"))

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	commits, err := repo.ListCommitsTopo("refs/heads/main", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) != 2 || commits[0].Message != "café" || commits[1].Message != "a.txt" || !commits[0].StatsLoaded || commits[0].Additions != 1 {
		t.Fatalf("commits = %+v, want café and a.txt with stats", commits)
	}
	// Editing the root replays b, which may only be re-signed after the
	// signer confirms from git log that the default key already signed it.
	if _, err := NewHistoryRewriter(repo).ApplyChanges([]ForgeChange{{OriginalHash: plumbing.NewHash(root), Operation: ForgeEdit, NewMessage: "a2\n"}}); err != nil {
		t.Fatalf("apply changes: %v", err)
	}
	gitOutput(t, dir, "config", "--unset", "log.showSignature")
	assertAllSigned(t, dir, "HEAD")
}

// A signed commit rewritten while signing is off loses its signature; the plan
// says so up front.
func TestPlanReportsSignaturesRemovedWhenSigningIsOff(t *testing.T) {
	fpr := setupTestGPG(t, "Test User <test@example.com>")
	dir := initGitRepo(t)
	gitOutput(t, dir, "config", "user.signingkey", fpr)
	commitAs(t, dir, "a.txt", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitOutput(t, dir, "add", "b.txt")
	gitOutput(t, dir, "commit", "-q", "-S", "-m", "signed")
	signed := plumbing.NewHash(strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD")))
	root := plumbing.NewHash(strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD~1")))

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	plan, err := NewHistoryRewriter(repo).Plan([]ForgeChange{{OriginalHash: root, NewMessage: "root"}})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.SignaturesRemoved) != 1 || plan.SignaturesRemoved[0] != signed {
		t.Fatalf("signatures removed = %v, want the signed commit", plan.SignaturesRemoved)
	}

	gitOutput(t, dir, "config", "commit.gpgsign", "true")
	if plan, err = NewHistoryRewriter(repo).Plan([]ForgeChange{{OriginalHash: root, NewMessage: "root"}}); err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.SignaturesRemoved) != 0 {
		t.Fatalf("signatures removed = %v although signing is on", plan.SignaturesRemoved)
	}
}

// A commit signed only with gpgsig-sha256 still counts as signed, although
// go-git's decoder drops that header.
func TestPlanReportsRemovedSHA256OnlySignature(t *testing.T) {
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "root")
	commitFile(t, dir, "b.txt", "b\n", "signed")

	raw := gitOutput(t, dir, "cat-file", "commit", "HEAD")
	header, message, _ := strings.Cut(raw, "\n\n")
	sig := "gpgsig-sha256 -----BEGIN PGP SIGNATURE-----\n placeholder\n -----END PGP SIGNATURE-----"
	cmd := exec.Command("git", "-C", dir, "hash-object", "-t", "commit", "-w", "--stdin")
	cmd.Stdin = strings.NewReader(header + "\n" + sig + "\n\n" + message)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("write commit with gpgsig-sha256: %v", err)
	}
	signed := plumbing.NewHash(strings.TrimSpace(string(out)))
	gitOutput(t, dir, "update-ref", "refs/heads/main", signed.String())
	root := plumbing.NewHash(rev(t, dir, "main~1"))

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	plan, err := NewHistoryRewriter(repo).Plan([]ForgeChange{{OriginalHash: root, NewMessage: "root, reworded"}})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.SignaturesRemoved) != 1 || plan.SignaturesRemoved[0] != signed {
		t.Fatalf("signatures removed = %v, want %s", plan.SignaturesRemoved, signed)
	}
}
