package gitops

import (
	"fmt"
	"net/url"
	"os"
	"strings"
)

// PushAccount is a forge token stored with `git-backtrack auth set`.
type PushAccount struct {
	Email string
	Forge string
	Token string
	// Host is the only host the token is ever sent to.
	Host string
}

const defaultGitLabHost = "gitlab.com"

func (r *Repository) ListPushAccounts() ([]PushAccount, error) {
	configs, err := r.ListMailAuthConfigs()
	if err != nil {
		return nil, err
	}
	accounts := make([]PushAccount, 0, len(configs))
	for _, cfg := range configs {
		if cfg.GitHubToken != "" {
			accounts = append(accounts, PushAccount{Email: cfg.Email, Forge: "GitHub", Token: cfg.GitHubToken, Host: "github.com"})
		}
		if cfg.GitLabToken != "" {
			host := strings.ToLower(strings.TrimSpace(cfg.GitLabHost))
			if host == "" {
				host = defaultGitLabHost
			}
			accounts = append(accounts, PushAccount{Email: cfg.Email, Forge: "GitLab", Token: cfg.GitLabToken, Host: host})
		}
	}
	return accounts, nil
}

// PushWithAccount pushes the checked-out branch over HTTPS with the account's
// token, replacing the remote branch only while it still points where this
// repository last saw it (its remote-tracking ref), so commits someone else
// pushed in the meantime are never overwritten.
func (r *Repository) PushWithAccount(account PushAccount) error {
	return r.pushWithAccount(account, false)
}

// ForcePushWithAccount is PushWithAccount without the safety check: the remote
// branch is replaced whatever it points at.
func (r *Repository) ForcePushWithAccount(account PushAccount) error {
	return r.pushWithAccount(account, true)
}

// pushTarget is where the checked-out branch is pushed.
type pushTarget struct {
	url string
	// dest is the branch ref on the remote.
	dest string
	// tracking is this repository's remote-tracking ref for dest; it may not
	// exist yet.
	tracking string
}

func (r *Repository) pushWithAccount(account PushAccount, force bool) error {
	target, err := r.pushTargetFor(account)
	if err != nil {
		return err
	}
	return r.push(target, account, force)
}

func (r *Repository) pushTargetFor(account PushAccount) (pushTarget, error) {
	branch := strings.TrimSpace(r.gitOutputIgnoreError("branch", "--show-current"))
	if branch == "" {
		return pushTarget{}, fmt.Errorf("cannot push detached HEAD")
	}
	remote := strings.TrimSpace(r.gitOutputIgnoreError("config", "branch."+branch+".remote"))
	if remote == "" {
		remote = "origin"
	}
	remoteURL, err := r.gitOutput("remote", "get-url", "--push", remote)
	if err != nil {
		return pushTarget{}, err
	}
	pushURL, err := tokenPushURL(strings.TrimSpace(remoteURL), account.Forge)
	if err != nil {
		return pushTarget{}, err
	}
	if err := validatePushHost(pushURL, account); err != nil {
		return pushTarget{}, err
	}
	dest := "refs/heads/" + branch
	if upstream := strings.TrimSpace(r.gitOutputIgnoreError("config", "branch."+branch+".merge")); strings.HasPrefix(upstream, "refs/heads/") {
		dest = upstream
	}
	return pushTarget{url: pushURL, dest: dest, tracking: "refs/remotes/" + remote + "/" + strings.TrimPrefix(dest, "refs/heads/")}, nil
}

// askpassScript answers git's prompts from the environment of the push
// command, so the token is never written to disk.
const askpassScript = "#!/bin/sh\ncase \"$1\" in\n*sername*) printf '%s\\n' \"$GIT_BACKTRACK_PUSH_USER\" ;;\n*) printf '%s\\n' \"$GIT_BACKTRACK_PUSH_TOKEN\" ;;\nesac\n"

func (r *Repository) push(target pushTarget, account PushAccount, force bool) error {
	head, err := r.gitOutput("rev-parse", "HEAD")
	if err != nil {
		return err
	}
	head = strings.TrimSpace(head)
	expected := strings.TrimSpace(r.gitOutputIgnoreError("rev-parse", "--verify", "--quiet", target.tracking))
	// Pushing to a URL gives git no remote-tracking ref to lease against, so
	// the expected value is spelled out; empty means the branch must not
	// exist on the remote yet.
	mode := "--force-with-lease=" + target.dest + ":" + expected
	if force {
		mode = "--force"
	}
	askpass, err := writeAskpass()
	if err != nil {
		return err
	}
	defer os.Remove(askpass)
	username := "oauth2"
	if account.Forge == "GitHub" {
		username = "x-access-token"
	}
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS="+askpass, "GIT_BACKTRACK_PUSH_USER="+username, "GIT_BACKTRACK_PUSH_TOKEN="+account.Token)
	// An empty credential.helper clears every configured helper, so none of
	// them is asked for or stores the token.
	if _, err := execGit(r.path, nil, env, "-c", "credential.helper=", "push", mode, target.url, head+":"+target.dest); err != nil {
		return fmt.Errorf("push: %w", err)
	}
	if expected != "" {
		// A push by URL leaves the remote-tracking ref behind; move it so the
		// next push leases against what is on the remote now.
		_, _ = execGit(r.path, nil, nil, "update-ref", "-m", "git-backtrack: push", target.tracking, head)
	}
	return nil
}

func (r *Repository) gitOutputIgnoreError(args ...string) string {
	output, err := r.gitOutput(args...)
	if err != nil {
		return ""
	}
	return output
}

func tokenPushURL(remoteURL, forge string) (string, error) {
	remoteURL = strings.TrimSpace(remoteURL)
	if strings.HasPrefix(remoteURL, "git@") {
		parts := strings.SplitN(strings.TrimPrefix(remoteURL, "git@"), ":", 2)
		if len(parts) == 2 {
			return "https://" + parts[0] + "/" + parts[1], nil
		}
	}
	u, err := url.Parse(remoteURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("unsupported remote URL for %s token push: %s", forge, remoteURL)
	}
	if u.Scheme == "ssh" {
		// The SSH user and port mean nothing to the forge's HTTPS endpoint.
		u.Scheme, u.Host = "https", u.Hostname()
	}
	if u.Scheme != "https" {
		return "", fmt.Errorf("unsupported remote URL scheme for token push: %s", u.Scheme)
	}
	u.User = nil
	return u.String(), nil
}

// validatePushHost only lets a token go to its account's host over HTTPS.
func validatePushHost(pushURL string, account PushAccount) error {
	u, err := url.Parse(pushURL)
	if err != nil {
		return err
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme == "https" && host == account.Host {
		return nil
	}
	if account.Forge == "GitLab" {
		return fmt.Errorf("refusing to send the GitLab token of %s to %s (allowed host: %s); for a self-hosted GitLab run: git-backtrack auth set --email %s --gitlab-host %s", account.Email, host, account.Host, account.Email, host)
	}
	return fmt.Errorf("refusing to send the %s token of %s to %s (allowed host: %s)", account.Forge, account.Email, host, account.Host)
}

func writeAskpass() (string, error) {
	f, err := os.CreateTemp("", "git-backtrack-askpass-*")
	if err != nil {
		return "", err
	}
	name := f.Name()
	if _, err := f.WriteString(askpassScript); err != nil {
		f.Close()
		os.Remove(name)
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(name)
		return "", err
	}
	if err := os.Chmod(name, 0700); err != nil {
		os.Remove(name)
		return "", err
	}
	return name, nil
}
