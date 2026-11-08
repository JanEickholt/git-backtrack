package tool

import (
	"errors"
	"flag"
	"io"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/Jan/git-backtrack/internal/gitops"
)

type ValidateResponse struct {
	OK                 bool            `json:"ok"`
	Ref                string          `json:"ref,omitempty"`
	Head               string          `json:"head,omitempty"`
	Summary            *PlanSummary    `json:"summary,omitempty"`
	ResolvedOperations []PlanOperation `json:"resolved_operations,omitempty"`
	Warnings           []Warning       `json:"warnings,omitempty"`
	Errors             []Error         `json:"errors,omitempty"`
}

type ApplyResponse struct {
	OK   bool   `json:"ok"`
	Ref  string `json:"ref,omitempty"`
	Head string `json:"head,omitempty"`
	// NewHead is the branch tip after a successful rewrite; Head stays the
	// pre-rewrite tip (the plan's expected_head).
	NewHead     string            `json:"new_head,omitempty"`
	Summary     *PlanSummary      `json:"summary,omitempty"`
	BackupRef   string            `json:"backup_ref,omitempty"`
	ChangedRefs map[string]string `json:"changed_refs,omitempty"`
	UpdatedRefs []string          `json:"updated_refs,omitempty"`
	Warnings    []Warning         `json:"warnings,omitempty"`
	Errors      []Error           `json:"errors,omitempty"`
}

func runValidate(args []string, stdout io.Writer, stderr io.Writer) int {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	repoPath := fs.String("path", ".", "path to git repository")
	planPath := fs.String("plan", "", "path to JSON plan")
	_ = fs.Bool("json", true, "emit JSON")
	compact := fs.Bool("compact", false, "emit JSON on a single line")
	if status, done := parseFlags(fs, args, stdout, nil); done {
		return status
	}

	result, status := validatePlanFromPath(*repoPath, *planPath)
	writeJSON(stdout, ValidateResponse{OK: len(result.errors) == 0, Ref: result.ref, Head: result.head, Summary: result.summary, ResolvedOperations: result.resolved, Warnings: result.warnings, Errors: result.errors}, *compact)
	return status
}

func runApply(args []string, stdout io.Writer, stderr io.Writer) int {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	repoPath := fs.String("path", ".", "path to git repository")
	planPath := fs.String("plan", "", "path to JSON plan")
	yes := fs.Bool("yes", false, "apply the history rewrite")
	allowUnsigned := fs.Bool("allow-unsigned", false, "leave commits unsigned when commit.gpgsign is on but no key exists for their author")
	_ = fs.Bool("json", true, "emit JSON")
	compact := fs.Bool("compact", false, "emit JSON on a single line")
	if status, done := parseFlags(fs, args, stdout, nil); done {
		return status
	}

	result, status := validatePlanFromPath(*repoPath, *planPath)
	if status != 0 {
		writeJSON(stdout, ApplyResponse{OK: false, Ref: result.ref, Head: result.head, Warnings: result.warnings, Errors: result.errors}, *compact)
		return status
	}
	if !*yes {
		result.errors = append(result.errors, errorObject("confirmation_required", "apply requires --yes"))
		writeJSON(stdout, ApplyResponse{OK: false, Ref: result.ref, Head: result.head, Summary: result.summary, Warnings: result.warnings, Errors: result.errors}, *compact)
		return 1
	}
	if len(result.changes) == 0 {
		writeJSON(stdout, ApplyResponse{OK: true, Ref: result.ref, Head: result.head, NewHead: result.head, Summary: result.summary, ChangedRefs: map[string]string{}, Warnings: result.warnings}, *compact)
		return 0
	}

	repo, err := gitops.Open(*repoPath)
	if err != nil {
		writeJSON(stdout, ApplyResponse{OK: false, Errors: []Error{errorObject("open_repository_failed", err.Error())}}, *compact)
		return 1
	}
	rewriter := gitops.NewHistoryRewriter(repo)
	rewriter.AllowUnsigned = *allowUnsigned
	rewriteResult, err := rewriter.Apply(result.rewrite)
	if err != nil {
		writeJSON(stdout, ApplyResponse{OK: false, Ref: result.ref, Head: result.head, Warnings: result.warnings, Errors: []Error{applyError(err)}}, *compact)
		return 1
	}

	newHead := result.head
	if !rewriteResult.NewHead.IsZero() {
		newHead = strings.ToLower(rewriteResult.NewHead.String())
	}
	warnings := result.warnings
	for _, hash := range rewriteResult.Unsigned {
		warnings = append(warnings, Warning{Code: "unsigned_commit", Message: "commit.gpgsign is on but no key exists for this author; commit left unsigned (--allow-unsigned)", Hash: strings.ToLower(hash.String())})
	}
	writeJSON(stdout, ApplyResponse{OK: true, Ref: result.ref, Head: result.head, NewHead: newHead, Summary: result.summary, BackupRef: rewriteResult.BackupRef, ChangedRefs: changedRefsJSON(rewriteResult.ChangedRefs), UpdatedRefs: rewriteResult.UpdatedRefs, Warnings: warnings}, *compact)
	return 0
}

// applyError classifies a failed apply. Conflicts and refusals already
// surfaced during validation; what is left is signing or I/O.
func applyError(err error) Error {
	var sigErr *gitops.SigningError
	if errors.As(err, &sigErr) {
		return errorObject("signing_failed", err.Error())
	}
	return errorObject("apply_failed", err.Error())
}

// changedRefsJSON renders old -> new commit ids; a dropped root has no
// replacement and maps to "".
func changedRefsJSON(refs map[plumbing.Hash]plumbing.Hash) map[string]string {
	out := make(map[string]string, len(refs))
	for oldHash, newHash := range refs {
		value := ""
		if !newHash.IsZero() {
			value = strings.ToLower(newHash.String())
		}
		out[strings.ToLower(oldHash.String())] = value
	}
	return out
}
