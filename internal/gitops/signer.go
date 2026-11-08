package gitops

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// SigningError reports that a rewritten commit needed a signature that could
// not be produced. Rewrites abort on it before any ref moves, so history is
// never left with silently unsigned commits.
type SigningError struct {
	Commit string
	Email  string
	Err    error
}

func (e *SigningError) Error() string {
	return fmt.Sprintf("cannot sign rewritten commit %s (author %s): %v", e.Commit, e.Email, e.Err)
}

func (e *SigningError) Unwrap() error { return e.Err }

// commitSigner decides, per author email, whether and how a rewritten commit
// is signed, and produces the signature. Resolution order:
//
//  1. a per-email key stored with `git-backtrack auth set` for the author;
//  2. when commit.gpgsign is on: the default user.signingkey, but only for
//     the configured user.email, an email that is a UID of that GPG key, or
//     a commit that keeps its original author and was already signed by
//     that same key (the default key is never attached to someone else's
//     commits);
//  3. otherwise the commit stays unsigned.
//
// When commit.gpgsign is on and step 2 finds no key for an author, signing
// fails loudly unless allowUnsigned is set.
type commitSigner struct {
	repo          *Repository
	base          *SigningConfig
	identityEmail string
	allowUnsigned bool

	perEmail         map[string]*SigningConfig
	defaultKeyLoaded bool
	defaultKeyEmails map[string]bool
	defaultKeyFprs   map[string]bool
	tempHomes        map[string]string
}

func newCommitSigner(repo *Repository, allowUnsigned bool) (*commitSigner, error) {
	base, err := repo.GetSigningConfig()
	if err != nil {
		return nil, fmt.Errorf("read signing config: %w", err)
	}
	identity, err := repo.GetUserIdentity()
	if err != nil {
		return nil, fmt.Errorf("read user identity: %w", err)
	}
	return &commitSigner{
		repo:          repo,
		base:          base,
		identityEmail: normalizeMail(identity.Email),
		allowUnsigned: allowUnsigned,
		perEmail:      map[string]*SigningConfig{},
		tempHomes:     map[string]string{},
	}, nil
}

// close removes temporary keyrings created for per-email private keys and
// stops the gpg-agent instances started for them.
func (s *commitSigner) close() {
	for _, home := range s.tempHomes {
		kill := exec.Command("gpgconf", "--kill", "gpg-agent")
		kill.Env = append(os.Environ(), "GNUPGHOME="+home)
		_ = kill.Run()
		os.RemoveAll(home)
	}
	s.tempHomes = map[string]string{}
}

// resolve returns the signing config for a commit authored by authorEmail
// that replaces original, nil when the commit must stay unsigned, or an error
// when signing is required but no usable key exists for that author.
func (s *commitSigner) resolve(authorEmail string, original plumbing.Hash) (*SigningConfig, error) {
	email := normalizeMail(authorEmail)
	if email != "" {
		cfg, ok := s.perEmail[email]
		if !ok {
			var err error
			cfg, err = s.repo.GetSigningConfigForEmail(email)
			if err != nil {
				return nil, fmt.Errorf("read per-email signing config: %w", err)
			}
			s.perEmail[email] = cfg
		}
		if cfg.SigningKey != "" || cfg.PrivateKey != "" {
			return cfg, nil
		}
	}
	if !s.base.SignCommits {
		return nil, nil
	}
	if email != "" && email == s.identityEmail {
		return s.base, nil
	}
	if email != "" && s.base.KeyType == "gpg" && s.base.SigningKey != "" {
		if s.defaultKeyHasEmail(email) || s.originallySignedByDefaultKey(original, email) {
			return s.base, nil
		}
	}
	if s.allowUnsigned {
		return nil, nil
	}
	return nil, fmt.Errorf("commit.gpgsign is enabled but no signing key is configured for %q "+
		"(user.signingkey is only used for user.email %q, the key's own UIDs, or commits it already signed). "+
		"Fix: `git-backtrack auth set --email %s --gpg-key <KEYID>`, run apply with --allow-unsigned, "+
		"or disable signing for this repo with `git config --local commit.gpgsign false`",
		email, s.identityEmail, email)
}

func (s *commitSigner) loadDefaultKey() {
	if s.defaultKeyLoaded {
		return
	}
	s.defaultKeyLoaded = true
	s.defaultKeyEmails = map[string]bool{}
	s.defaultKeyFprs = map[string]bool{}
	cmd := exec.Command(s.gpgProgram(s.base), "--with-colons", "--list-keys", s.base.SigningKey)
	cmd.Env = os.Environ()
	out, err := cmd.Output()
	if err != nil {
		return
	}
	for _, email := range parseGPGUIDEmails(string(out)) {
		s.defaultKeyEmails[email] = true
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) > 9 && fields[0] == "fpr" && fields[9] != "" {
			s.defaultKeyFprs[strings.ToUpper(fields[9])] = true
		}
	}
}

func (s *commitSigner) defaultKeyHasEmail(email string) bool {
	s.loadDefaultKey()
	return s.defaultKeyEmails[email]
}

// originallySignedByDefaultKey reports whether original keeps the same author
// email and already carried a good signature from the default key, so
// re-signing it attaches no new identity.
func (s *commitSigner) originallySignedByDefaultKey(original plumbing.Hash, email string) bool {
	if original.IsZero() {
		return false
	}
	commit, err := s.repo.repo.CommitObject(original)
	if err != nil || commit.PGPSignature == "" || normalizeMail(commit.Author.Email) != email {
		return false
	}
	s.loadDefaultKey()
	if len(s.defaultKeyFprs) == 0 {
		return false
	}
	cmd := exec.Command("git", "-C", s.repo.path, "log", "-1", "--format=%G?%n%GP%n%GF", original.String())
	cmd.Env = os.Environ()
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) == 0 || (lines[0] != "G" && lines[0] != "U") {
		return false
	}
	for _, fpr := range lines[1:] {
		if fpr = strings.ToUpper(strings.TrimSpace(fpr)); fpr != "" && s.defaultKeyFprs[fpr] {
			return true
		}
	}
	return false
}

// parseGPGUIDEmails extracts normalized emails from `gpg --with-colons` uid
// records, skipping revoked and expired UIDs.
func parseGPGUIDEmails(output string) []string {
	var emails []string
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Split(line, ":")
		if len(fields) < 10 || fields[0] != "uid" || fields[1] == "r" || fields[1] == "e" {
			continue
		}
		uid := fields[9]
		if start, end := strings.LastIndex(uid, "<"), strings.LastIndex(uid, ">"); start >= 0 && end > start {
			uid = uid[start+1 : end]
		}
		if email := normalizeMail(uid); strings.Contains(email, "@") {
			emails = append(emails, email)
		}
	}
	return emails
}

// sign returns commitHash signed for authorEmail. signed is false when the
// commit stays unsigned by policy. Any failure to sign a commit that needs a
// signature is returned as a *SigningError.
func (s *commitSigner) sign(commitHash plumbing.Hash, authorEmail string, original plumbing.Hash) (newHash plumbing.Hash, signed bool, err error) {
	fail := func(err error) (plumbing.Hash, bool, error) {
		return commitHash, false, &SigningError{Commit: shortHash(original), Email: authorEmail, Err: err}
	}
	cfg, err := s.resolve(authorEmail, original)
	if err != nil {
		return fail(err)
	}
	if cfg == nil {
		return commitHash, false, nil
	}

	commit, err := s.repo.repo.CommitObject(commitHash)
	if err != nil {
		return fail(err)
	}
	commit.PGPSignature = ""
	payload, err := encodeCommit(s.repo, commit)
	if err != nil {
		return fail(err)
	}

	var sig string
	switch cfg.KeyType {
	case "gpg", "", "x509":
		sig, err = s.signGPG(payload, cfg)
	case "ssh":
		sig, err = s.signSSH(payload, cfg)
	default:
		err = fmt.Errorf("unsupported signing format %q (gpg.format); openpgp, x509 and ssh are supported", cfg.KeyType)
	}
	if err != nil {
		return fail(err)
	}
	if strings.TrimSpace(sig) == "" {
		return fail(fmt.Errorf("signer returned an empty signature"))
	}

	commit.PGPSignature = sig
	obj := s.repo.repo.Storer.NewEncodedObject()
	obj.SetType(plumbing.CommitObject)
	if err := commit.Encode(obj); err != nil {
		return fail(err)
	}
	newHash, err = s.repo.repo.Storer.SetEncodedObject(obj)
	if err != nil {
		return fail(err)
	}
	stored, err := s.repo.repo.CommitObject(newHash)
	if err != nil || strings.TrimSpace(stored.PGPSignature) == "" {
		return fail(fmt.Errorf("signature missing from stored commit %s", shortHash(newHash)))
	}
	return newHash, true, nil
}

func encodeCommit(repo *Repository, commit *object.Commit) ([]byte, error) {
	obj := repo.repo.Storer.NewEncodedObject()
	obj.SetType(plumbing.CommitObject)
	if err := commit.Encode(obj); err != nil {
		return nil, err
	}
	reader, err := obj.Reader()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(reader)
}

func (s *commitSigner) gpgProgram(cfg *SigningConfig) string {
	if cfg.KeyType == "x509" {
		if cfg.Program != "" {
			return cfg.Program
		}
		return "gpgsm"
	}
	if cfg.KeyType != "ssh" && cfg.Program != "" {
		return cfg.Program
	}
	if s.base.KeyType != "ssh" && s.base.KeyType != "x509" && s.base.Program != "" {
		return s.base.Program
	}
	return "gpg"
}

// signGPG mirrors git's own invocation (`gpg --status-fd=2 -bsau <key>`, the
// same for gpgsm/x509) and, like git, only trusts the result when the program
// reports SIG_CREATED.
func (s *commitSigner) signGPG(payload []byte, cfg *SigningConfig) (string, error) {
	program := s.gpgProgram(cfg)
	env := os.Environ()
	if cfg.PrivateKey != "" {
		home, err := s.tempGPGHome(program, cfg.PrivateKey)
		if err != nil {
			return "", err
		}
		env = append(env, "GNUPGHOME="+home)
	}

	// Like git, fall back to the committer identity when no key is set.
	key := strings.TrimSpace(cfg.SigningKey)
	if key == "" && cfg == s.base {
		key = s.identityEmail
	}
	args := []string{"--status-fd=2", "-bsa"}
	if key != "" {
		args = append(args, "-u", key)
	}
	cmd := exec.Command(program, args...)
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if runErr != nil || !strings.Contains(stderr.String(), "[GNUPG:] SIG_CREATED ") {
		detail := gpgErrorDetail(stderr.String())
		if runErr == nil {
			runErr = fmt.Errorf("gpg did not report SIG_CREATED")
		}
		if detail != "" {
			return "", fmt.Errorf("gpg failed to sign with key %q: %s: %w", cfg.SigningKey, detail, runErr)
		}
		return "", fmt.Errorf("gpg failed to sign with key %q: %w", cfg.SigningKey, runErr)
	}
	return stdout.String(), nil
}

// gpgErrorDetail keeps gpg's human-readable lines and drops [GNUPG:] status
// noise so error messages stay short.
func gpgErrorDetail(stderr string) string {
	var lines []string
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "[GNUPG:]") {
			continue
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "; ")
}

func (s *commitSigner) tempGPGHome(program, privateKey string) (string, error) {
	if home, ok := s.tempHomes[privateKey]; ok {
		return home, nil
	}
	home, err := os.MkdirTemp("", "git-backtrack-gnupg-*")
	if err != nil {
		return "", err
	}
	if err := os.Chmod(home, 0700); err != nil {
		os.RemoveAll(home)
		return "", err
	}
	importCmd := exec.Command(program, "--batch", "--import")
	importCmd.Env = append(os.Environ(), "GNUPGHOME="+home)
	importCmd.Stdin = strings.NewReader(privateKey)
	if out, err := importCmd.CombinedOutput(); err != nil {
		os.RemoveAll(home)
		return "", fmt.Errorf("gpg import of per-email key failed: %s: %w", strings.TrimSpace(string(out)), err)
	}
	s.tempHomes[privateKey] = home
	return home, nil
}

func (s *commitSigner) signSSH(payload []byte, cfg *SigningConfig) (string, error) {
	program := "ssh-keygen"
	if cfg == s.base && cfg.Program != "" {
		program = cfg.Program
	}
	tmpDir, err := os.MkdirTemp("", "git-backtrack-ssh-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)

	keyPath := strings.TrimSpace(cfg.SigningKey)
	switch {
	case cfg.PrivateKey != "":
		keyPath = filepath.Join(tmpDir, "id")
		if err := os.WriteFile(keyPath, []byte(cfg.PrivateKey), 0600); err != nil {
			return "", fmt.Errorf("write ssh private key: %w", err)
		}
	case strings.HasPrefix(keyPath, "key::") || strings.HasPrefix(keyPath, "ssh-"):
		// Literal public key: ssh-keygen signs through ssh-agent.
		keyPath = filepath.Join(tmpDir, "id.pub")
		literal := strings.TrimPrefix(strings.TrimSpace(cfg.SigningKey), "key::")
		if err := os.WriteFile(keyPath, []byte(literal+"\n"), 0600); err != nil {
			return "", fmt.Errorf("write ssh public key: %w", err)
		}
	default:
		if keyPath, err = expandTilde(keyPath); err != nil {
			return "", err
		}
	}
	if keyPath == "" {
		return "", fmt.Errorf("user.signingkey is empty; ssh signing needs a key path")
	}

	payloadPath := filepath.Join(tmpDir, "commit")
	if err := os.WriteFile(payloadPath, payload, 0600); err != nil {
		return "", err
	}
	cmd := exec.Command(program, "-Y", "sign", "-f", keyPath, "-n", "git", payloadPath)
	cmd.Env = os.Environ()
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("ssh-keygen sign failed: %s: %w", strings.TrimSpace(string(out)), err)
	}
	sig, err := os.ReadFile(payloadPath + ".sig")
	if err != nil {
		return "", fmt.Errorf("read ssh signature: %w", err)
	}
	return string(sig), nil
}

// SignCommit signs commitHash for its author using the same policy as
// history rewrites. It is used by the debug mode of the TUI binary.
func (r *Repository) SignCommit(commitHash plumbing.Hash) (plumbing.Hash, error) {
	commit, err := r.repo.CommitObject(commitHash)
	if err != nil {
		return commitHash, err
	}
	signer, err := newCommitSigner(r, false)
	if err != nil {
		return commitHash, err
	}
	defer signer.close()
	newHash, _, err := signer.sign(commitHash, commit.Author.Email, commitHash)
	return newHash, err
}

func shortHash(hash plumbing.Hash) string {
	return hash.String()[:7]
}
