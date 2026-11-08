package gitops

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
)

type CommitInfo struct {
	Hash        plumbing.Hash
	ShortHash   string
	AuthorName  string
	AuthorEmail string
	AuthorDate  time.Time
	Message     string
	Parents     []plumbing.Hash
	Additions   int
	Deletions   int
	StatsLoaded bool
	IsUnpushed  bool
}

type CommitStats struct {
	Additions int
	Deletions int
}

func (c CommitInfo) HasStats() bool {
	return c.StatsLoaded || c.Additions != 0 || c.Deletions != 0
}

type SigningConfig struct {
	SignCommits bool
	SigningKey  string
	PrivateKey  string
	KeyType     string
	// Program overrides the signing binary (gpg.program / gpg.ssh.program).
	Program string
}

type MailAuthConfig struct {
	Email       string
	GitHubToken string
	GitLabToken string
	// GitLabHost is the host the GitLab token may be sent to; empty means
	// gitlab.com.
	GitLabHost        string
	GPGKey            string
	GPGPrivateKey     string
	GPGFingerprint    string
	GPGKeyID          string
	GPGPrivateKeyPath string
	SSHPrivateKey     string
	SSHPrivateKeyPath string
}

type UserIdentity struct {
	Name  string
	Email string
}

type ForgeOperation int

const (
	ForgeEdit ForgeOperation = iota
	ForgeDrop
	ForgeCombine
)

type ForgeChange struct {
	OriginalHash     plumbing.Hash
	Operation        ForgeOperation
	NewAuthor        *AuthorInfo
	NewMessage       string
	NewDate          *time.Time
	NewCommitterDate *time.Time
	CombineGroup     []plumbing.Hash
	CombineAnchor    plumbing.Hash
}

func (c ForgeChange) HasChanges() bool {
	return c.Operation != ForgeEdit || c.NewAuthor != nil || c.NewDate != nil || c.NewCommitterDate != nil || c.NewMessage != ""
}

type AuthorInfo struct {
	Name  string
	Email string
}

// Validate rejects identities that cannot be written as a well-formed git
// author line: an empty name or email, angle brackets (they delimit the
// email), and line breaks or NUL bytes (they would inject extra headers into
// the commit object).
func (a AuthorInfo) Validate() error {
	if strings.TrimSpace(a.Name) == "" {
		return errors.New("author name is empty")
	}
	if strings.TrimSpace(a.Email) == "" {
		return errors.New("author email is empty")
	}
	for _, part := range []string{a.Name, a.Email} {
		if err := ValidateIdentityPart(part); err != nil {
			return err
		}
	}
	return nil
}

// ValidateMessage refuses a replacement message git cannot store: a NUL byte
// ends the message for every git tool, and git refuses to commit a blank one.
func ValidateMessage(message string) error {
	if strings.ContainsRune(message, 0) {
		return errors.New("message contains a NUL byte, which git cannot store")
	}
	if strings.TrimSpace(message) == "" {
		return errors.New("message is blank")
	}
	return nil
}

// ValidateIdentityPart refuses a name or email that would break the commit
// header it is written into.
func ValidateIdentityPart(part string) error {
	if strings.ContainsAny(part, "<>\n\r\x00") {
		return fmt.Errorf("%q contains <, >, a line break or a NUL byte", part)
	}
	return nil
}

// ValidateCommitDate refuses dates a commit cannot hold: git stores them as
// seconds since 1970-01-01 UTC and rejects anything earlier.
func ValidateCommitDate(date time.Time) error {
	if date.Before(time.Unix(0, 0)) {
		return fmt.Errorf("%s is before 1970-01-01, which git cannot store", date.Format(time.RFC3339))
	}
	return nil
}

type RewriteResult struct {
	// BackupRef is the refs/backtrack-backup/<timestamp> prefix holding every
	// branch the rewrite moved, as it was before (empty when no ref moved).
	BackupRef string
	// ChangedRefs maps every replaced or removed commit to the commit that now
	// takes its place: the rewritten commit, the fold it joined, or for a
	// dropped commit its rewritten parent (zero when a dropped root left
	// nothing behind).
	ChangedRefs map[plumbing.Hash]plumbing.Hash
	// NewHead is the checked-out branch tip after the rewrite (zero when the
	// tip did not change).
	NewHead plumbing.Hash
	// UpdatedRefs lists the branch refs that moved.
	UpdatedRefs []string
	// SkippedRefs lists branches whose tip was rewritten but which were left
	// pointing at the old history.
	SkippedRefs []SkippedRef
	// Unsigned lists the original commits whose rewrite was left unsigned
	// although signing was configured; only populated when
	// HistoryRewriter.AllowUnsigned is set.
	Unsigned []plumbing.Hash
}

type SkippedRef struct {
	Ref    string
	Reason string
}
