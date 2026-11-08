// Command git-backtrack edits local git history: the interactive TUI by
// default, the JSON tool mode for scripts (git-backtrack help --json), and
// the auth subcommands for per-email tokens and signing keys.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Jan/git-backtrack/internal/gitops"
	"github.com/Jan/git-backtrack/internal/tool"
	"github.com/Jan/git-backtrack/internal/tui"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes one invocation and returns its exit status: 0 on success, 1
// when the work failed, 2 for an invalid invocation.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "auth" {
		return runAuth(args[1:], stdout, stderr)
	}
	// Any first argument that is not a flag names a command; tool.Run
	// reports unknown ones instead of silently starting the TUI.
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return tool.Run(args, stdout, stderr)
	}

	fs := flag.NewFlagSet("git-backtrack", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repoPath := fs.String("path", ".", "path to git repository")
	showVersion := fs.Bool("version", false, "show version information")
	debugMode := fs.Bool("debug", false, "print repository and signing diagnostics without starting the TUI (read-only)")
	graphView := fs.Bool("graph", false, "show graph rendering in the overview")
	graphOrderValue := fs.String("graph-order", "topo", "graph order: topo, date, author-date, or first-parent")
	cleanView := fs.Bool("clean", false, "disable graph and aligned column spacing in the overview (default)")
	plainView := fs.Bool("plain", false, "disable graph rendering but keep aligned column spacing")
	timezoneView := fs.Bool("timezone", false, "show timezone offsets in commit timestamps")
	showTimezone := fs.Bool("show-timezone", false, "alias for --timezone")
	emailView := fs.Bool("email", false, "show author emails in the overview")
	showEmail := fs.Bool("show-email", false, "alias for --email")
	lineDiffs := fs.Bool("line-diffs", false, "show +N/-N line diff stats in the overview")
	showLineDiffs := fs.Bool("show-line-diffs", false, "alias for --line-diffs")
	allowUnsigned := fs.Bool("allow-unsigned", false, "leave commits unsigned when commit.gpgsign is on but no key exists for their author (also a setting in the TUI)")
	if status, done := parseCommandLine(fs, args, stderr, "commands go first (run git-backtrack help --json)"); done {
		return status
	}

	if *showVersion {
		fmt.Fprintf(stdout, "git-backtrack %s (commit: %s, built: %s)\n", version, commit, date)
		return 0
	}

	graphOrder, err := gitops.ParseGraphOrder(*graphOrderValue)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
	}

	repo, err := gitops.Open(*repoPath)
	if err != nil {
		fmt.Fprintf(stderr, "Error opening repository: %v\n", err)
		return 1
	}
	if *debugMode {
		return runDebug(repo, stdout, stderr)
	}

	startLineDiffs := *lineDiffs || *showLineDiffs
	model := tui.NewModelWithOptions(repo, tui.Options{
		CleanView:     !*graphView && !*plainView || *cleanView,
		PlainView:     *plainView && !*cleanView,
		ShowTimezone:  *timezoneView || *showTimezone,
		ShowEmail:     *emailView || *showEmail,
		HideLineDiffs: !startLineDiffs,
		GraphOrder:    graphOrder,
		AllowUnsigned: *allowUnsigned,
	})
	if _, err := tea.NewProgram(model, tea.WithAltScreen()).Run(); err != nil {
		fmt.Fprintf(stderr, "Error running TUI: %v\n", err)
		return 1
	}
	return 0
}

// runDebug prints what the TUI would start from: the newest commits and the
// signing configuration. It changes nothing.
func runDebug(repo *gitops.Repository, stdout, stderr io.Writer) int {
	commits, err := repo.ListAllCommitsWithStats(gitops.DefaultGraphOrder(), false)
	if err != nil {
		fmt.Fprintf(stderr, "Error listing commits: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Found %d commits\n", len(commits))
	for i, c := range commits {
		if i >= 10 {
			fmt.Fprintln(stdout, "... (showing first 10)")
			break
		}
		fmt.Fprintf(stdout, "  %s %s <%s> %s\n", c.ShortHash, c.AuthorName, c.AuthorEmail, c.AuthorDate.Format("2006-01-02"))
	}
	sigCfg, err := repo.GetSigningConfig()
	if err != nil {
		fmt.Fprintf(stderr, "signing config error: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "SignCommits: %v\nSigningKey: %q\nKeyType: %q\n", sigCfg.SignCommits, sigCfg.SigningKey, sigCfg.KeyType)
	return 0
}

func runAuth(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		printAuthUsage(stdout)
		return 0
	}
	commands := map[string]func([]string, io.Writer, io.Writer) int{
		"set":    authSet,
		"remove": authRemove,
		"get":    authGet,
		"list":   authList,
	}
	command, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "unknown auth command: %s\n", args[0])
		printAuthUsage(stderr)
		return 2
	}
	return command(args[1:], stdout, stderr)
}

// authSet stores or updates the credentials of one email; flags left out
// keep their stored values.
func authSet(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("auth set", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("path", ".", "path to git repository")
	email := fs.String("email", "", "email address to attach credentials to")
	githubToken := fs.String("github-token", "", "GitHub auth token for the email")
	gitlabToken := fs.String("gitlab-token", "", "GitLab auth token for the email")
	gitlabHost := fs.String("gitlab-host", "", "host the GitLab token may be sent to (default gitlab.com); set it for a self-hosted GitLab")
	gpgPrivateKey := fs.String("gpg-private-key", "", "GPG private key file for the email (copied into git config)")
	gpgKey := fs.String("gpg-key", "", "GPG key id/fingerprint already in your keyring to sign this email's commits (nothing secret is stored)")
	sshPrivateKey := fs.String("ssh-private-key", "", "SSH private key file for the email")
	global := fs.Bool("global", true, "store in global git config (default)")
	local := fs.Bool("local", false, "store in local repository config instead of global config")
	if status, done := parseCommandLine(fs, args, stderr, "every value needs its flag, e.g. --email EMAIL"); done {
		return status
	}
	provided := providedFlags(fs)
	if !slices.ContainsFunc([]string{"github-token", "gitlab-token", "gitlab-host", "gpg-key", "gpg-private-key", "ssh-private-key"}, func(name string) bool { return provided[name] }) {
		fmt.Fprintln(stderr, "Error: nothing to store; pass --github-token, --gitlab-token, --gitlab-host, --gpg-key, --gpg-private-key or --ssh-private-key")
		return 2
	}
	repo, err := gitops.Open(*path)
	if err != nil {
		fmt.Fprintf(stderr, "Error opening repository: %v\n", err)
		return 1
	}
	useGlobal := *global && !*local
	cfg := gitops.MailAuthConfig{Email: *email}
	getExisting := repo.GetLocalMailAuthConfig
	if useGlobal {
		getExisting = repo.GetGlobalMailAuthConfig
	}
	if existing, err := getExisting(*email); err == nil {
		cfg = *existing
	}
	cfg.Email = *email
	if provided["github-token"] {
		cfg.GitHubToken = *githubToken
	}
	if provided["gitlab-token"] {
		cfg.GitLabToken = *gitlabToken
	}
	if provided["gitlab-host"] {
		cfg.GitLabHost = *gitlabHost
	}
	if provided["gpg-private-key"] && strings.TrimSpace(*gpgPrivateKey) == "" {
		cfg.GPGPrivateKey = ""
		cfg.GPGFingerprint = ""
		cfg.GPGKeyID = ""
		cfg.GPGKey = ""
	}
	if strings.TrimSpace(*gpgPrivateKey) != "" {
		privateKey, fingerprint, keyID, err := gitops.ReadGPGPrivateKey(*gpgPrivateKey)
		if err != nil {
			fmt.Fprintf(stderr, "Error reading GPG private key: %v\n", err)
			return 1
		}
		cfg.GPGPrivateKey = privateKey
		cfg.GPGFingerprint = fingerprint
		cfg.GPGKeyID = keyID
		cfg.GPGKey = ""
	}
	if provided["gpg-key"] {
		if provided["gpg-private-key"] && strings.TrimSpace(*gpgPrivateKey) != "" && strings.TrimSpace(*gpgKey) != "" {
			fmt.Fprintln(stderr, "Error: use either --gpg-key or --gpg-private-key, not both")
			return 2
		}
		cfg.GPGKey = strings.TrimSpace(*gpgKey)
		if cfg.GPGKey != "" {
			cfg.GPGPrivateKey = ""
			cfg.GPGFingerprint = ""
			cfg.GPGKeyID = ""
			cfg.GPGPrivateKeyPath = ""
		}
	}
	if provided["ssh-private-key"] && strings.TrimSpace(*sshPrivateKey) == "" {
		cfg.SSHPrivateKey = ""
	}
	if strings.TrimSpace(*sshPrivateKey) != "" {
		key, err := gitops.ReadSSHKey(*sshPrivateKey)
		if err != nil {
			fmt.Fprintf(stderr, "Error reading SSH private key: %v\n", err)
			return 1
		}
		cfg.SSHPrivateKey = key
	}
	if err := repo.SetMailAuthConfig(cfg, useGlobal); err != nil {
		fmt.Fprintf(stderr, "Error storing auth config: %v\n", err)
		return 1
	}
	scope := "local"
	if useGlobal {
		scope = "global"
	}
	fmt.Fprintf(stdout, "stored %s auth config for %s\n", scope, strings.TrimSpace(*email))
	if cfg.GitHubToken != "" || cfg.GitLabToken != "" || cfg.GPGPrivateKey != "" || cfg.SSHPrivateKey != "" {
		fmt.Fprintln(stdout, "note: tokens are stored in plaintext and private keys base64-encoded, not encrypted, in git config; anyone who can read that config can recover them")
	}
	return 0
}

// authRemove deletes every credential stored for one email in one scope.
func authRemove(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("auth remove", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("path", ".", "path to git repository")
	email := fs.String("email", "", "email address whose credentials to delete")
	global := fs.Bool("global", true, "remove from global git config (default)")
	local := fs.Bool("local", false, "remove from local repository config instead of global config")
	if status, done := parseCommandLine(fs, args, stderr, "every value needs its flag, e.g. --email EMAIL"); done {
		return status
	}
	repo, err := gitops.Open(*path)
	if err != nil {
		fmt.Fprintf(stderr, "Error opening repository: %v\n", err)
		return 1
	}
	scope := "local"
	if *global && !*local {
		scope = "global"
	}
	removed, err := repo.RemoveMailAuthConfig(*email, scope == "global")
	if err != nil {
		fmt.Fprintf(stderr, "Error removing auth config: %v\n", err)
		return 1
	}
	if !removed {
		fmt.Fprintf(stderr, "no %s auth config for %s\n", scope, strings.TrimSpace(*email))
		return 1
	}
	fmt.Fprintf(stdout, "removed %s auth config for %s\n", scope, strings.TrimSpace(*email))
	return 0
}

// authGet prints the credentials stored for one email, tokens masked
// unless --show-tokens is given.
func authGet(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("auth get", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("path", ".", "path to git repository")
	email := fs.String("email", "", "email address to read credentials for")
	showTokens := fs.Bool("show-tokens", false, "print full token values (SECRET: prints plaintext tokens)")
	if status, done := parseCommandLine(fs, args, stderr, "every value needs its flag, e.g. --email EMAIL"); done {
		return status
	}
	repo, err := gitops.Open(*path)
	if err != nil {
		fmt.Fprintf(stderr, "Error opening repository: %v\n", err)
		return 1
	}
	warnShowTokens(stderr, *showTokens)
	cfg, err := repo.GetMailAuthConfig(*email)
	if err != nil {
		fmt.Fprintf(stderr, "Error reading auth config: %v\n", err)
		return 1
	}
	printMailAuth(stdout, *cfg, *showTokens)
	return 0
}

// authList prints every stored email's credentials, tokens masked unless
// --show-tokens is given.
func authList(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("auth list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("path", ".", "path to git repository")
	showTokens := fs.Bool("show-tokens", false, "print full token values (SECRET: prints plaintext tokens)")
	if status, done := parseCommandLine(fs, args, stderr, "every value needs its flag, e.g. --email EMAIL"); done {
		return status
	}
	repo, err := gitops.Open(*path)
	if err != nil {
		fmt.Fprintf(stderr, "Error opening repository: %v\n", err)
		return 1
	}
	warnShowTokens(stderr, *showTokens)
	configs, err := repo.ListMailAuthConfigs()
	if err != nil {
		fmt.Fprintf(stderr, "Error listing auth configs: %v\n", err)
		return 1
	}
	for _, cfg := range configs {
		printMailAuth(stdout, cfg, *showTokens)
	}
	return 0
}

// parseCommandLine parses args into fs. done reports that the invocation is
// over: -h printed the usage (status 0), or a malformed flag or a stray
// argument was reported (status 2, with hint for the latter).
func parseCommandLine(fs *flag.FlagSet, args []string, stderr io.Writer, hint string) (status int, done bool) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, true
		}
		return 2, true
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "Error: unexpected argument %q; %s\n", fs.Arg(0), hint)
		return 2, true
	}
	return 0, false
}

func providedFlags(fs *flag.FlagSet) map[string]bool {
	provided := map[string]bool{}
	fs.Visit(func(f *flag.Flag) {
		provided[f.Name] = true
	})
	return provided
}

func printAuthUsage(out io.Writer) {
	fmt.Fprintln(out, `Usage:
  git-backtrack auth set --email EMAIL [--github-token TOKEN] [--gitlab-token TOKEN [--gitlab-host HOST]] [--gpg-key KEYID | --gpg-private-key PATH] [--ssh-private-key PATH] [--global] [--local] [--path PATH]
  git-backtrack auth get --email EMAIL [--show-tokens] [--path PATH]
  git-backtrack auth list [--show-tokens] [--path PATH]
  git-backtrack auth remove --email EMAIL [--global] [--local] [--path PATH]

Signing: rewritten commits by EMAIL are signed with the per-email key.
  --gpg-key KEYID          use a key already in your gpg keyring (recommended; stores only the id)
  --gpg-private-key PATH   copy an exported private key into git config (encoded, NOT encrypted)
Pass an empty value (e.g. --gpg-key "") to remove a setting.

Pushing (TUI result screen): a GitHub token is only sent to github.com, a GitLab
token only to --gitlab-host (default gitlab.com). Tokens are stored in plaintext
in git config.

Warning: --show-tokens prints full secret tokens in plaintext. Do not use it
in shared terminals, logs, CI output or agent transcripts; the default output
masks tokens to their last 4 characters.`)
}

func warnShowTokens(stderr io.Writer, show bool) {
	if show {
		fmt.Fprintln(stderr, "warning: --show-tokens prints secrets in plaintext")
	}
}

func printMailAuth(out io.Writer, cfg gitops.MailAuthConfig, showTokens bool) {
	fmt.Fprintf(out, "%s\n", cfg.Email)
	fmt.Fprintf(out, "  github-token: %s\n", printableSecret(cfg.GitHubToken, showTokens))
	fmt.Fprintf(out, "  gitlab-token: %s\n", printableSecret(cfg.GitLabToken, showTokens))
	if cfg.GitLabHost != "" {
		fmt.Fprintf(out, "  gitlab-host: %s\n", cfg.GitLabHost)
	}
	fmt.Fprintf(out, "  gpg-key: %s\n", valueOrUnset(gpgStatus(cfg)))
	fmt.Fprintf(out, "  ssh-private-key: %s\n", sshStatus(cfg))
}

func sshStatus(cfg gitops.MailAuthConfig) string {
	if cfg.SSHPrivateKeyPath != "" {
		return "[path: " + cfg.SSHPrivateKeyPath + "]"
	}
	if cfg.SSHPrivateKey != "" {
		return "<set>"
	}
	return "<unset>"
}

func gpgStatus(cfg gitops.MailAuthConfig) string {
	var keyInfo string
	if cfg.GPGFingerprint != "" {
		keyInfo = cfg.GPGFingerprint
	} else if cfg.GPGKeyID != "" {
		keyInfo = cfg.GPGKeyID
	} else {
		keyInfo = cfg.GPGKey
	}
	if cfg.GPGPrivateKeyPath != "" {
		if keyInfo != "" {
			return keyInfo + " [path: " + cfg.GPGPrivateKeyPath + "]"
		}
		return "[path: " + cfg.GPGPrivateKeyPath + "]"
	}
	return keyInfo
}

func printableSecret(value string, show bool) string {
	if value == "" {
		return "<unset>"
	}
	if show {
		return value
	}
	if len(value) <= 4 {
		return "****"
	}
	return "****" + value[len(value)-4:]
}

func valueOrUnset(value string) string {
	if value == "" {
		return "<unset>"
	}
	return value
}
