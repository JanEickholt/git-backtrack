package gitops

import (
	"fmt"
	"slices"
	"strings"

	"github.com/go-git/go-git/v5/plumbing/object"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/ianaindex"
)

// textDecoder returns the decoder from a commit's declared encoding to UTF-8,
// nil when its text already is UTF-8 (no encoding header means UTF-8).
func textDecoder(declared object.MessageEncoding) (*encoding.Decoder, error) {
	name := strings.TrimSpace(string(declared))
	if name == "" || strings.EqualFold(name, "utf-8") || strings.EqualFold(name, "utf8") {
		return nil, nil
	}
	enc, err := ianaindex.IANA.Encoding(name)
	if err != nil || enc == nil {
		return nil, fmt.Errorf("commit text is stored as %q, which git-backtrack cannot convert to UTF-8", name)
	}
	return enc.NewDecoder(), nil
}

// refuseUnconvertibleText rejects identity and message changes to commits
// whose text is in an encoding with no UTF-8 decoder, since the new UTF-8
// text cannot be mixed into it.
func (hr *HistoryRewriter) refuseUnconvertibleText(plan *RewritePlan) error {
	var errs PlanErrors
	for hash, change := range plan.changes {
		if change.NewAuthor == nil && change.NewMessage == "" {
			continue
		}
		commit, err := hr.commitObject(plan, hash)
		if err != nil {
			return err
		}
		if _, err := textDecoder(commit.Encoding); err != nil {
			errs = append(errs, &PlanError{Code: "unsupported_encoding", Hash: hash, Message: err.Error()})
		}
	}
	if len(errs) > 0 {
		return sortPlanErrors(errs)
	}
	return nil
}

// convertTextToUTF8 re-encodes the commit's identities and message as UTF-8
// and drops the encoding header. Planning refused encodings with no decoder.
func (n *plannedCommit) convertTextToUTF8() {
	decoder, err := textDecoder(n.encoding)
	n.encoding = ""
	if err != nil || decoder == nil {
		return
	}
	for _, text := range []*string{&n.author.Name, &n.author.Email, &n.committer.Name, &n.committer.Email, &n.message} {
		if converted, err := decoder.String(*text); err == nil {
			*text = converted
		}
	}
}

// findRemovedSignatures records the rewritten commits that lose their
// signature because the signer would leave them unsigned on purpose.
func (hr *HistoryRewriter) findRemovedSignatures(plan *RewritePlan) error {
	if !slices.ContainsFunc(plan.nodes, (*plannedCommit).replacesSigned) {
		return nil
	}
	signer, err := newCommitSigner(hr.repo, false)
	if err != nil {
		return err
	}
	defer signer.close()
	for _, node := range plan.nodes {
		if !node.replacesSigned() {
			continue
		}
		// An error means a signature is required but cannot be made, which
		// apply reports as signing_failed instead.
		if cfg, err := signer.resolve(node.author.Email, node.meta.Hash); err == nil && cfg == nil {
			plan.SignaturesRemoved = append(plan.SignaturesRemoved, node.original.Hash)
		}
	}
	return nil
}

func (n *plannedCommit) replacesSigned() bool {
	return isSigned(n.original) || isSigned(n.meta)
}

func isSigned(commit *object.Commit) bool {
	return commit.PGPSignature != "" || slices.ContainsFunc(commit.ExtraHeaders, func(header object.ExtraHeader) bool {
		return strings.HasPrefix(header.Key, "gpgsig")
	})
}
