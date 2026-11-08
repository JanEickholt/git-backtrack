package gitops

import (
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func commitWithDates(hash plumbing.Hash, authorWhen time.Time, committerWhen time.Time) *object.Commit {
	return &object.Commit{
		Hash:      hash,
		Author:    object.Signature{When: authorWhen},
		Committer: object.Signature{When: committerWhen},
	}
}

// A rewrite that changes only the author date must produce a committer date
// 60-150s after it, deterministically derived from the original hash.
func TestResolveCommitterWhenAutoDiverges(t *testing.T) {
	newAuthor := time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC)
	hash := plumbing.NewHash("1234567890abcdef1234567890abcdef12345678")
	change := ForgeChange{OriginalHash: hash, NewDate: &newAuthor}
	original := commitWithDates(hash, time.Time{}, time.Time{})

	got := ResolveCommitterWhen(original, change)
	diff := got.Sub(newAuthor)
	if diff < minCommitterOffsetSeconds*time.Second || diff > maxCommitterOffsetSeconds*time.Second {
		t.Fatalf("committer offset = %s, want within [60s,150s]", diff)
	}
	if !ResolveCommitterWhen(original, change).Equal(got) {
		t.Fatalf("offset not deterministic: %s vs %s", ResolveCommitterWhen(original, change), got)
	}
}

// The derived committer date stays in the committer's own time zone.
func TestResolveCommitterWhenKeepsCommitterZone(t *testing.T) {
	newAuthor := time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC)
	hash := plumbing.NewHash("1234567890abcdef1234567890abcdef12345678")
	berlin := time.FixedZone("", 2*60*60)
	original := commitWithDates(hash, time.Time{}, time.Date(2020, 1, 1, 0, 0, 0, 0, berlin))

	got := ResolveCommitterWhen(original, ForgeChange{OriginalHash: hash, NewDate: &newAuthor})
	if zone := got.Format("-0700"); zone != "+0200" {
		t.Fatalf("committer zone = %s, want the committer's +0200", zone)
	}
}

// An explicit committer_date must win over the auto offset.
func TestResolveCommitterWhenExplicitWins(t *testing.T) {
	newAuthor := time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC)
	explicit := time.Date(2024, 5, 2, 23, 59, 0, 0, time.UTC)
	hash := plumbing.NewHash("1234567890abcdef1234567890abcdef12345678")
	change := ForgeChange{OriginalHash: hash, NewDate: &newAuthor, NewCommitterDate: &explicit}
	original := commitWithDates(hash, time.Time{}, time.Time{})

	if got := ResolveCommitterWhen(original, change); !got.Equal(explicit) {
		t.Fatalf("committer = %s, want explicit %s", got, explicit)
	}
}

// Rewrites touching neither date must preserve original divergence exactly.
func TestResolveCommitterWhenPreservesUntouchedDates(t *testing.T) {
	authorWhen := time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC)
	committerWhen := time.Date(2024, 5, 1, 10, 7, 33, 0, time.UTC)
	hash := plumbing.NewHash("1234567890abcdef1234567890abcdef12345678")
	change := ForgeChange{NewMessage: "message-only edit"}
	original := commitWithDates(hash, authorWhen, committerWhen)

	if got := ResolveCommitterWhen(original, change); !got.Equal(committerWhen) {
		t.Fatalf("committer = %s, want untouched %s", got, committerWhen)
	}
}

// Different original hashes should not all collapse onto one offset value.
func TestDivergeFromHashVaries(t *testing.T) {
	base := time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC)
	seen := make(map[int]bool)
	for i := 0; i < 32; i++ {
		hash := plumbing.NewHash(padHashPrefix(i))
		offset := int(divergeFromHash(base, hash).Sub(base).Seconds())
		seen[offset] = true
	}
	if len(seen) < 4 {
		t.Fatalf("offsets barely vary across hashes: %v", seen)
	}
}

func padHashPrefix(i int) string {
	hex := "0123456789abcdef"
	prefix := string(hex[i%16]) + string(hex[(i/16)%16])
	return prefix + strings.Repeat("0", 38)
}
