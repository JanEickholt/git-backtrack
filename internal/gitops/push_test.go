package gitops

import "testing"

func TestTokenPushURL(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "https", in: "https://github.com/acme/repo.git", want: "https://github.com/acme/repo.git"},
		{name: "https credentials", in: "https://old:secret@gitlab.com/acme/repo.git", want: "https://gitlab.com/acme/repo.git"},
		{name: "ssh", in: "git@github.com:acme/repo.git", want: "https://github.com/acme/repo.git"},
		{name: "ssh url", in: "ssh://git@github.com/acme/repo.git", want: "https://github.com/acme/repo.git"},
		{name: "ssh url with port", in: "ssh://git@gitlab.example.com:2222/acme/repo.git", want: "https://gitlab.example.com/acme/repo.git"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tokenPushURL(tc.in, "GitHub")
			if err != nil {
				t.Fatalf("tokenPushURL error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("tokenPushURL = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTokenPushURLRejectsHTTP(t *testing.T) {
	if _, err := tokenPushURL("http://github.com/acme/repo.git", "GitHub"); err == nil {
		t.Fatalf("tokenPushURL accepted http remote")
	}
}

func TestValidatePushHost(t *testing.T) {
	github := PushAccount{Email: "a@example.com", Forge: "GitHub", Host: "github.com"}
	gitlab := PushAccount{Email: "b@example.com", Forge: "GitLab", Host: "gitlab.com"}
	selfHosted := PushAccount{Email: "c@example.com", Forge: "GitLab", Host: "git.example.org"}
	for _, tc := range []struct {
		url     string
		account PushAccount
		ok      bool
	}{
		{"https://github.com/acme/repo.git", github, true},
		{"https://evil.example/acme/repo.git", github, false},
		{"https://gitlab.com/acme/repo.git", gitlab, true},
		{"https://git.example.org/acme/repo.git", gitlab, false},
		{"https://git.example.org/acme/repo.git", selfHosted, true},
		{"http://git.example.org/acme/repo.git", selfHosted, false},
	} {
		if err := validatePushHost(tc.url, tc.account); (err == nil) != tc.ok {
			t.Errorf("validatePushHost(%s, %s host %s) = %v, want ok %v", tc.url, tc.account.Forge, tc.account.Host, err, tc.ok)
		}
	}
}

// A rewritten branch is pushed with a lease on the remote-tracking ref: it
// replaces what this repository last saw on the remote, never a commit
// someone else pushed since.
func TestPushLeasesAgainstTheRemoteTrackingRef(t *testing.T) {
	remote := t.TempDir()
	gitOutput(t, remote, "init", "-q", "--bare", "-b", "main")
	dir := initGitRepo(t)
	commitFile(t, dir, "a.txt", "a\n", "a")
	gitOutput(t, dir, "remote", "add", "origin", remote)
	gitOutput(t, dir, "push", "-q", "-u", "origin", "main")
	gitOutput(t, dir, "commit", "-q", "--amend", "-m", "rewritten")

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	target := pushTarget{url: remote, dest: "refs/heads/main", tracking: "refs/remotes/origin/main"}
	account := PushAccount{Forge: "GitHub", Token: "unused"}
	if err := repo.push(target, account, false); err != nil {
		t.Fatalf("lease push of a rewrite: %v", err)
	}
	if got, want := rev(t, remote, "main"), rev(t, dir, "HEAD"); got != want {
		t.Fatalf("remote main = %s, want %s", got, want)
	}
	if got, want := rev(t, dir, "origin/main"), rev(t, dir, "HEAD"); got != want {
		t.Fatalf("origin/main = %s after push, want %s", got, want)
	}

	other := t.TempDir()
	gitOutput(t, other, "clone", "-q", remote, ".")
	commitFile(t, other, "b.txt", "b\n", "pushed by someone else")
	gitOutput(t, other, "push", "-q", "origin", "main")
	theirs := rev(t, other, "HEAD")

	gitOutput(t, dir, "commit", "-q", "--amend", "-m", "rewritten again")
	if err := repo.push(target, account, false); err == nil {
		t.Fatal("lease push overwrote a commit pushed by someone else")
	}
	if got := rev(t, remote, "main"); got != theirs {
		t.Fatalf("remote main = %s, want their commit %s kept", got, theirs)
	}
	if err := repo.push(target, account, true); err != nil {
		t.Fatalf("force push: %v", err)
	}
}

func TestListPushAccounts(t *testing.T) {
	dir := initGitRepo(t)
	t.Setenv("HOME", t.TempDir())

	repo, err := Open(dir)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	if err := repo.SetMailAuthConfig(MailAuthConfig{Email: "alice@example.com", GitHubToken: "gh"}, false); err != nil {
		t.Fatalf("set alice config: %v", err)
	}
	if err := repo.SetMailAuthConfig(MailAuthConfig{Email: "bob@example.com", GitLabToken: "gl", GitLabHost: "Git.Example.org"}, false); err != nil {
		t.Fatalf("set bob config: %v", err)
	}

	accounts, err := repo.ListPushAccounts()
	if err != nil {
		t.Fatalf("list push accounts: %v", err)
	}
	if len(accounts) != 2 || accounts[0].Email != "alice@example.com" || accounts[0].Forge != "GitHub" || accounts[0].Host != "github.com" || accounts[1].Email != "bob@example.com" || accounts[1].Forge != "GitLab" || accounts[1].Host != "git.example.org" {
		t.Fatalf("accounts = %+v", accounts)
	}
}
