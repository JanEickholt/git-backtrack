package gitops

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// gitConfigValue reads one effective config value through the git CLI so the
// result honors every scope git itself uses (system, global, XDG, local,
// worktree, include/includeIf and GIT_CONFIG_* overrides). Missing keys
// return ok=false without error.
func (r *Repository) gitConfigValue(args ...string) (string, bool, error) {
	cmd := exec.Command("git", append([]string{"-C", r.path, "config"}, args...)...)
	cmd.Env = os.Environ()
	output, err := cmd.CombinedOutput()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
			return "", false, nil
		}
		text := strings.TrimSpace(string(output))
		if text == "" {
			return "", false, err
		}
		return "", false, fmt.Errorf("git config %s: %s: %w", strings.Join(args, " "), text, err)
	}
	return strings.TrimRight(string(output), "\r\n"), true, nil
}

func (r *Repository) GetUserIdentity() (*UserIdentity, error) {
	name, _, err := r.gitConfigValue("--get", "user.name")
	if err != nil {
		return nil, err
	}
	email, _, err := r.gitConfigValue("--get", "user.email")
	if err != nil {
		return nil, err
	}
	return &UserIdentity{Name: name, Email: email}, nil
}

// GetSigningConfig returns the effective default signing setup from git
// config: commit.gpgsign, user.signingkey, gpg.format and the signing program.
// The last scope wins, exactly like git, so a local commit.gpgsign=false
// overrides a global true.
func (r *Repository) GetSigningConfig() (*SigningConfig, error) {
	cfg := &SigningConfig{}

	sign, ok, err := r.gitConfigValue("--type=bool", "--get", "commit.gpgsign")
	if err != nil {
		return nil, err
	}
	cfg.SignCommits = ok && sign == "true"

	if cfg.SigningKey, _, err = r.gitConfigValue("--get", "user.signingkey"); err != nil {
		return nil, err
	}
	format, _, err := r.gitConfigValue("--get", "gpg.format")
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "openpgp":
		cfg.KeyType = "gpg"
		if format == "" && looksLikeSSHKey(cfg.SigningKey) {
			cfg.KeyType = "ssh"
		}
	case "ssh":
		cfg.KeyType = "ssh"
	default:
		cfg.KeyType = strings.ToLower(strings.TrimSpace(format))
	}

	programKeys := []string{"gpg.openpgp.program", "gpg.program"}
	if cfg.KeyType == "ssh" {
		programKeys = []string{"gpg.ssh.program"}
	}
	for _, key := range programKeys {
		value, ok, err := r.gitConfigValue("--get", key)
		if err != nil {
			return nil, err
		}
		if ok && strings.TrimSpace(value) != "" {
			cfg.Program = strings.TrimSpace(value)
			break
		}
	}
	return cfg, nil
}

func looksLikeSSHKey(key string) bool {
	return strings.HasPrefix(key, "ssh:") || strings.HasPrefix(key, "ssh-") ||
		strings.HasPrefix(key, "key::") || strings.Contains(key, ".pub")
}

func normalizeMail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func mailAuthSection(email string) string {
	return "git-backtrack-mail-" + hex.EncodeToString([]byte(normalizeMail(email)))
}

func mailAuthKey(email, key string) string {
	return mailAuthSection(email) + "." + key
}

func expandTilde(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "~" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return home, nil
	}
	if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, path[2:]), nil
	}
	return path, nil
}

func ReadSSHKey(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("ssh key path is required")
	}
	path, err := expandTilde(path)
	if err != nil {
		return "", err
	}
	key, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if len(key) == 0 {
		return "", fmt.Errorf("ssh key file is empty: %s", path)
	}
	return string(key), nil
}

func ReadGPGPrivateKey(path string) (string, string, string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", "", "", fmt.Errorf("gpg private key path is required")
	}
	path, err := expandTilde(path)
	if err != nil {
		return "", "", "", err
	}
	key, err := os.ReadFile(path)
	if err != nil {
		return "", "", "", err
	}
	cmd := exec.Command("gpg", "--import-options", "show-only", "--with-colons", "--import", path)
	cmd.Env = os.Environ()
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", "", "", fmt.Errorf("gpg inspect failed: %s: %w", strings.TrimSpace(string(output)), err)
	}
	fingerprint := parseGPGFingerprint(string(output))
	if fingerprint == "" {
		return "", "", "", fmt.Errorf("gpg private key fingerprint not found")
	}
	keyID := fingerprint
	if len(fingerprint) > 16 {
		keyID = fingerprint[len(fingerprint)-16:]
	}
	return string(key), fingerprint, keyID, nil
}

func parseGPGFingerprint(output string) string {
	wantSecretFingerprint := false
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Split(line, ":")
		if len(fields) == 0 {
			continue
		}
		if fields[0] == "sec" {
			wantSecretFingerprint = true
			continue
		}
		if wantSecretFingerprint && len(fields) > 9 && fields[0] == "fpr" && strings.TrimSpace(fields[9]) != "" {
			return strings.TrimSpace(fields[9])
		}
	}
	return ""
}

func (r *Repository) configGet(scope, key string) (string, bool, error) {
	if scope == "" {
		return r.gitConfigValue("--get", key)
	}
	return r.gitConfigValue(scope, "--get", key)
}

func (r *Repository) configSet(global bool, key, value string) error {
	scope := "--local"
	if global {
		scope = "--global"
	}
	cmd := exec.Command("git", "-C", r.path, "config", scope, key, value)
	cmd.Env = os.Environ()
	if output, err := cmd.CombinedOutput(); err != nil {
		text := strings.TrimSpace(string(output))
		if text == "" {
			return err
		}
		return fmt.Errorf("git config %s %s: %s: %w", scope, key, text, err)
	}
	return nil
}

func (r *Repository) configUnset(global bool, key string) error {
	scope := "--local"
	if global {
		scope = "--global"
	}
	cmd := exec.Command("git", "-C", r.path, "config", scope, "--unset", key)
	cmd.Env = os.Environ()
	if output, err := cmd.CombinedOutput(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 5 {
			return nil
		}
		text := strings.TrimSpace(string(output))
		if text == "" {
			return err
		}
		return fmt.Errorf("git config %s --unset %s: %s: %w", scope, key, text, err)
	}
	return nil
}

func (r *Repository) configSetOrUnset(global bool, key, value string) error {
	if value == "" {
		return r.configUnset(global, key)
	}
	return r.configSet(global, key, value)
}

func (r *Repository) SetMailAuthConfig(cfg MailAuthConfig, global bool) error {
	cfg.Email = normalizeMail(cfg.Email)
	if cfg.Email == "" {
		return fmt.Errorf("email is required")
	}
	if err := r.configSet(global, mailAuthKey(cfg.Email, "email"), cfg.Email); err != nil {
		return err
	}
	if err := r.configSetOrUnset(global, mailAuthKey(cfg.Email, "github-token"), cfg.GitHubToken); err != nil {
		return err
	}
	if err := r.configSetOrUnset(global, mailAuthKey(cfg.Email, "gitlab-token"), cfg.GitLabToken); err != nil {
		return err
	}
	if err := r.configSetOrUnset(global, mailAuthKey(cfg.Email, "gpg-private-key"), base64.StdEncoding.EncodeToString([]byte(cfg.GPGPrivateKey))); err != nil {
		return err
	}
	if cfg.GPGPrivateKey == "" {
		if err := r.configUnset(global, mailAuthKey(cfg.Email, "gpg-private-key")); err != nil {
			return err
		}
	}
	if err := r.configSetOrUnset(global, mailAuthKey(cfg.Email, "gpg-fingerprint"), cfg.GPGFingerprint); err != nil {
		return err
	}
	if err := r.configSetOrUnset(global, mailAuthKey(cfg.Email, "gpg-key-id"), cfg.GPGKeyID); err != nil {
		return err
	}
	if err := r.configSetOrUnset(global, mailAuthKey(cfg.Email, "gpg-private-key-path"), cfg.GPGPrivateKeyPath); err != nil {
		return err
	}
	if cfg.GPGPrivateKey != "" || cfg.GPGKey == "" {
		if err := r.configUnset(global, mailAuthKey(cfg.Email, "gpg-key")); err != nil {
			return err
		}
		if err := r.configUnset(global, mailAuthKey(cfg.Email, "pgp-key")); err != nil {
			return err
		}
	} else if err := r.configSet(global, mailAuthKey(cfg.Email, "gpg-key"), cfg.GPGKey); err != nil {
		return err
	}
	if err := r.configSetOrUnset(global, mailAuthKey(cfg.Email, "ssh-private-key"), base64.StdEncoding.EncodeToString([]byte(cfg.SSHPrivateKey))); err != nil {
		return err
	}
	if cfg.SSHPrivateKey == "" {
		if err := r.configUnset(global, mailAuthKey(cfg.Email, "ssh-private-key")); err != nil {
			return err
		}
	}
	if err := r.configSetOrUnset(global, mailAuthKey(cfg.Email, "ssh-private-key-path"), cfg.SSHPrivateKeyPath); err != nil {
		return err
	}
	return nil
}

func (r *Repository) GetMailAuthConfig(email string) (*MailAuthConfig, error) {
	return r.getMailAuthConfig(email, []string{"--local", "--global"})
}

func (r *Repository) GetGlobalMailAuthConfig(email string) (*MailAuthConfig, error) {
	return r.getMailAuthConfig(email, []string{"--global"})
}

func (r *Repository) GetLocalMailAuthConfig(email string) (*MailAuthConfig, error) {
	return r.getMailAuthConfig(email, []string{"--local"})
}

func (r *Repository) getMailAuthConfig(email string, scopes []string) (*MailAuthConfig, error) {
	email = normalizeMail(email)
	if email == "" {
		return nil, fmt.Errorf("email is required")
	}
	cfg := &MailAuthConfig{Email: email}
	for _, item := range []struct {
		key string
		set func(string)
	}{
		{"github-token", func(v string) { cfg.GitHubToken = v }},
		{"gitlab-token", func(v string) { cfg.GitLabToken = v }},
		{"gpg-private-key", func(v string) {
			decoded, err := base64.StdEncoding.DecodeString(v)
			if err == nil {
				cfg.GPGPrivateKey = string(decoded)
			}
		}},
		{"gpg-fingerprint", func(v string) { cfg.GPGFingerprint = v }},
		{"gpg-key-id", func(v string) { cfg.GPGKeyID = v }},
		{"gpg-key", func(v string) { cfg.GPGKey = v }},
		{"pgp-key", func(v string) {
			if cfg.GPGKey == "" {
				cfg.GPGKey = v
			}
		}},
		{"ssh-private-key", func(v string) {
			decoded, err := base64.StdEncoding.DecodeString(v)
			if err == nil {
				cfg.SSHPrivateKey = string(decoded)
			}
		}},
		{"gpg-private-key-path", func(v string) { cfg.GPGPrivateKeyPath = v }},
		{"ssh-private-key-path", func(v string) { cfg.SSHPrivateKeyPath = v }},
	} {
		for _, scope := range scopes {
			value, ok, err := r.configGet(scope, mailAuthKey(email, item.key))
			if err != nil {
				return nil, err
			}
			if ok {
				item.set(value)
				break
			}
		}
	}
	return cfg, nil
}

func (r *Repository) ListMailAuthConfigs() ([]MailAuthConfig, error) {
	emails := map[string]bool{}
	for _, scope := range []string{"--global", "--local"} {
		cmd := exec.Command("git", "-C", r.path, "config", scope, "--get-regexp", `^git-backtrack-mail-[0-9a-f]+\.email$`)
		cmd.Env = os.Environ()
		output, err := cmd.CombinedOutput()
		if err != nil {
			if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
				continue
			}
			text := strings.TrimSpace(string(output))
			if text == "" {
				return nil, err
			}
			return nil, fmt.Errorf("git config --get-regexp mail auth: %s: %w", text, err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				emails[normalizeMail(fields[1])] = true
			}
		}
	}

	keys := make([]string, 0, len(emails))
	for email := range emails {
		keys = append(keys, email)
	}
	sort.Strings(keys)

	configs := make([]MailAuthConfig, 0, len(keys))
	for _, email := range keys {
		cfg, err := r.GetMailAuthConfig(email)
		if err != nil {
			return nil, err
		}
		configs = append(configs, *cfg)
	}
	return configs, nil
}

func (r *Repository) GetSigningConfigForEmail(email string) (*SigningConfig, error) {
	cfg, err := r.GetSigningConfig()
	if err != nil {
		return nil, err
	}
	// Don't leak the default user.signingkey to a different identity.
	// Per-email signing must use an explicitly configured per-email key.
	cfg.SigningKey = ""
	cfg.PrivateKey = ""
	cfg.KeyType = ""
	cfg.Program = ""

	mailCfg, err := r.GetMailAuthConfig(email)
	if err != nil {
		return nil, err
	}
	if mailCfg.GPGPrivateKey != "" {
		cfg.PrivateKey = mailCfg.GPGPrivateKey
		cfg.SigningKey = mailCfg.GPGFingerprint
		if cfg.SigningKey == "" {
			cfg.SigningKey = mailCfg.GPGKeyID
		}
		cfg.KeyType = "gpg"
	} else if mailCfg.GPGKey != "" {
		cfg.SigningKey = mailCfg.GPGKey
		cfg.KeyType = "gpg"
	} else if mailCfg.SSHPrivateKey != "" {
		cfg.PrivateKey = mailCfg.SSHPrivateKey
		cfg.KeyType = "ssh"
	}
	return cfg, nil
}
