package gitops

import (
	"encoding/binary"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

const (
	minCommitterOffsetSeconds = 60
	maxCommitterOffsetSeconds = 150
)

// ResolveCommitterWhen returns the committer date for a rewritten commit.
//
// Policy: an explicit NewCommitterDate always wins. Otherwise, when the plan
// changes the author date, the committer date derives from it plus a
// deterministic 60–150s offset taken from the ORIGINAL commit hash — so
// rewrites are reproducible and author/committer dates never come out
// identical (uniform equality is itself a fingerprint). The derived date keeps
// the original committer's time zone, which says where the committer was, not
// when the change was authored. When the plan touches neither date, the
// original author/committer divergence is preserved untouched.
func ResolveCommitterWhen(original *object.Commit, change ForgeChange) time.Time {
	if change.NewCommitterDate != nil {
		return *change.NewCommitterDate
	}
	if change.NewDate != nil {
		return divergeFromHash(*change.NewDate, original.Hash).In(original.Committer.When.Location())
	}
	return original.Committer.When
}

// divergeFromHash offsets t by 60–150 seconds chosen deterministically from
// the hash's first two bytes. Same input hash always yields the same offset.
func divergeFromHash(t time.Time, hash plumbing.Hash) time.Time {
	span := maxCommitterOffsetSeconds - minCommitterOffsetSeconds + 1
	offset := minCommitterOffsetSeconds + int(binary.BigEndian.Uint16(hash[0:2]))%span
	return t.Add(time.Duration(offset) * time.Second)
}
