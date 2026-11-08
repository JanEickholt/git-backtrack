package tool

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/Jan/git-backtrack/internal/gitops"
)

const planVersion = 1
const minHashPrefixLength = 7
const defaultListLimit = 5

type Plan struct {
	Version      int             `json:"version"`
	Ref          string          `json:"ref"`
	ExpectedHead string          `json:"expected_head"`
	Operations   []PlanOperation `json:"operations"`
}

type PlanOperation struct {
	Op            string   `json:"op"`
	Hash          string   `json:"hash,omitempty"`
	Hashes        []string `json:"hashes,omitempty"`
	Anchor        string   `json:"anchor,omitempty"`
	AuthorName    *string  `json:"author_name,omitempty"`
	AuthorEmail   *string  `json:"author_email,omitempty"`
	AuthorDate    *string  `json:"author_date,omitempty"`
	Message       *string  `json:"message,omitempty"`
	Adjustment    *string  `json:"adjustment,omitempty"`
	CommitterDate *string  `json:"committer_date,omitempty"`
	Days          *int     `json:"days,omitempty"`
	PerDayHours   *float64 `json:"per_day_hours,omitempty"`
	TotalHours    *float64 `json:"total_hours,omitempty"`
	StartDate     *string  `json:"start_date,omitempty"`
}

type Error struct {
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Hash    string   `json:"hash,omitempty"`
	Matches []string `json:"matches,omitempty"`
}

type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hash    string `json:"hash,omitempty"`
}

type Commit struct {
	Hash        string   `json:"hash"`
	ShortHash   string   `json:"short_hash"`
	Parents     []string `json:"parents"`
	AuthorName  string   `json:"author_name"`
	AuthorEmail string   `json:"author_email"`
	AuthorDate  string   `json:"author_date"`
	Subject     string   `json:"subject"`
	Message     string   `json:"message"`
	Additions   *int     `json:"additions,omitempty"`
	Deletions   *int     `json:"deletions,omitempty"`
}

type ListResponse struct {
	OK        bool     `json:"ok"`
	Ref       string   `json:"ref"`
	Head      string   `json:"head"`
	Branch    string   `json:"branch,omitempty"`
	Total     int      `json:"total"`
	Limit     int      `json:"limit,omitempty"`
	Offset    int      `json:"offset,omitempty"`
	Remaining int      `json:"remaining,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
	Commits   []Commit `json:"commits"`
	Errors    []Error  `json:"errors,omitempty"`
}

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

type BackupEntry struct {
	Name string `json:"name"`
	Ref  string `json:"ref"`
	// Kind is "rewrite" for backups taken by apply and "restore" for the
	// undo backups taken by restore.
	Kind      string `json:"kind"`
	CreatedAt string `json:"created_at,omitempty"`
}

type BackupsResponse struct {
	OK      bool          `json:"ok"`
	Backups []BackupEntry `json:"backups"`
	Errors  []Error       `json:"errors,omitempty"`
}

type RestoreResponse struct {
	OK        bool   `json:"ok"`
	BackupRef string `json:"backup_ref,omitempty"`
	// UndoBackupRef holds the restored branches as they were before this
	// restore; restoring it undoes the restore.
	UndoBackupRef string    `json:"undo_backup_ref,omitempty"`
	RestoredRefs  []string  `json:"restored_refs,omitempty"`
	Warnings      []Warning `json:"warnings,omitempty"`
	Errors        []Error   `json:"errors,omitempty"`
}

type HelpResponse struct {
	OK                  bool              `json:"ok"`
	Name                string            `json:"name"`
	Description         string            `json:"description"`
	Workflow            []string          `json:"workflow"`
	Commands            []CommandHelp     `json:"commands"`
	HashRules           HashRules         `json:"hash_rules"`
	PlanSchema          PlanSchema        `json:"plan_schema"`
	OperationSchemas    []OperationSchema `json:"operation_schemas"`
	ExamplePlan         Plan              `json:"example_plan"`
	ResponseShapes      map[string]string `json:"response_shapes"`
	ErrorCodes          []string          `json:"error_codes"`
	WarningCodes        []string          `json:"warning_codes"`
	ExitCodes           map[string]string `json:"exit_codes"`
	SafetyNotes         []string          `json:"safety_notes"`
	RecommendedSequence []string          `json:"recommended_sequence"`
}

type CommandHelp struct {
	Name        string   `json:"name"`
	Usage       string   `json:"usage"`
	Description string   `json:"description"`
	Flags       []string `json:"flags"`
}

type HashRules struct {
	MinimumPrefixLength int      `json:"minimum_prefix_length"`
	Accepted            []string `json:"accepted"`
	Rejected            []string `json:"rejected"`
}

type PlanSchema struct {
	Version      string `json:"version"`
	Ref          string `json:"ref"`
	ExpectedHead string `json:"expected_head"`
	Operations   string `json:"operations"`
}

type OperationSchema struct {
	Op          string   `json:"op"`
	Required    []string `json:"required"`
	Optional    []string `json:"optional,omitempty"`
	Description string   `json:"description"`
}

type validationResult struct {
	plan     Plan
	ref      string
	head     string
	commits  []gitops.CommitInfo
	resolved []PlanOperation
	changes  []gitops.ForgeChange
	rewrite  *gitops.RewritePlan
	summary  *PlanSummary
	warnings []Warning
	errors   []Error
}

func Run(args []string, stdout io.Writer, stderr io.Writer) int {
	if len(args) == 0 {
		status, _ := invalidInvocation(stdout, args, "unknown_command", "missing command; run git-backtrack help --json")
		return status
	}

	switch args[0] {
	case "help":
		return runHelp(args[1:], stdout, stderr)
	case "list":
		return runList(args[1:], stdout, stderr)
	case "validate":
		return runValidate(args[1:], stdout, stderr)
	case "apply":
		return runApply(args[1:], stdout, stderr)
	case "backups":
		return runBackups(args[1:], stdout, stderr)
	case "restore":
		return runRestore(args[1:], stdout, stderr)
	default:
		status, _ := invalidInvocation(stdout, args, "unknown_command", fmt.Sprintf("unknown command %q; run git-backtrack help --json", args[0]))
		return status
	}
}

func runHelp(args []string, stdout io.Writer, stderr io.Writer) int {
	fs := flag.NewFlagSet("help", flag.ContinueOnError)
	_ = fs.Bool("json", true, "emit JSON")
	compact := fs.Bool("compact", false, "emit JSON on a single line")
	if status, done := parseFlags(fs, args, stdout, nil); done {
		return status
	}
	writeJSON(stdout, toolHelp(), *compact)
	return 0
}

func runList(args []string, stdout io.Writer, stderr io.Writer) int {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	repoPath := fs.String("path", ".", "path to git repository")
	refArg := fs.String("ref", "", "ref or branch to list, defaults to HEAD")
	limit := fs.Int("limit", defaultListLimit, "maximum number of newest commits to return (0 or negative disables the limit)")
	offset := fs.Int("offset", 0, "number of newest commits to skip before applying --limit (ignored unless > 0)")
	all := fs.Bool("all", false, "return every reachable commit (overrides --limit)")
	stats := fs.Bool("stats", false, "include additions/deletions per commit (omitted by default to keep responses small)")
	date := fs.String("date", "", "only commits on this date (YYYY-MM-DD)")
	dateRange := fs.String("date-range", "", "only commits in this date range (YYYY-MM-DD..YYYY-MM-DD)")
	since := fs.String("since", "", "only commits on or after this date/time")
	after := fs.String("after", "", "alias for --since")
	until := fs.String("until", "", "only commits on or before this date/time")
	before := fs.String("before", "", "alias for --until")
	author := fs.String("author", "", "only commits whose author \"Name <email>\" matches this git regular expression")
	email := fs.String("email", "", "only commits whose author email matches this regular expression (case-insensitive); combines with --author")
	mail := fs.String("mail", "", "alias for --email")
	fields := fs.String("fields", "", "comma-separated projection of commit fields (hash, short_hash, parents, author_name, author_email, author_date, subject, message, additions, deletions); omitted keys stay out of the response; requesting additions/deletions implies --stats")
	_ = fs.Bool("json", true, "emit JSON")
	compact := fs.Bool("compact", false, "emit JSON on a single line")
	// A bare number is shorthand for --limit (list 20); an explicit --limit wins.
	var positionalLimit *int
	takeLimit := func(arg string) error {
		parsed, err := strconv.Atoi(arg)
		if err != nil || positionalLimit != nil {
			return fmt.Errorf("unexpected argument %q (a single bare number sets --limit)", arg)
		}
		positionalLimit = &parsed
		return nil
	}
	if status, done := parseFlags(fs, args, stdout, takeLimit); done {
		return status
	}
	if positionalLimit != nil && !flagSet(fs, "limit") {
		*limit = *positionalLimit
	}
	fields2 := strings.TrimSpace(*fields)
	var projection fieldProjection
	if fields2 != "" {
		parsed, fieldErr := parseListFields(fields2)
		if fieldErr != nil {
			writeJSON(stdout, failureResponse{Errors: []Error{errorObject(fieldErr.code, fieldErr.message)}}, *compact)
			return 2
		}
		projection = parsed
	}
	includeStats := *stats || projection.wantsStats()
	filter, filterErr := buildListFilter(*date, *dateRange, firstNonEmpty(*since, *after), firstNonEmpty(*until, *before), *author, firstNonEmpty(*email, *mail))
	if filterErr != nil {
		writeJSON(stdout, failureResponse{Errors: []Error{errorObject(filterErr.code, filterErr.message)}}, *compact)
		return 2
	}
	repo, err := gitops.Open(*repoPath)
	if err != nil {
		writeJSON(stdout, failureResponse{Errors: []Error{errorObject("open_repository_failed", err.Error())}}, *compact)
		return 1
	}
	ref, refHash, branch, err := resolveRef(repo, *refArg)
	if err != nil {
		writeJSON(stdout, failureResponse{Errors: []Error{errorObject("resolve_ref_failed", err.Error())}}, *compact)
		return 1
	}
	total, err := repo.CountCommitsFromRef(ref, filter)
	if err != nil {
		writeJSON(stdout, failureResponse{Ref: ref, Head: refHash, Errors: []Error{errorObject("count_commits_failed", err.Error())}}, *compact)
		return 1
	}

	effectiveLimit, effectiveOffset, remaining, truncated := listWindow(total, *limit, *offset, *all)
	commits, err := repo.ListCommitsFromRefWindowWithStats(ref, includeStats, effectiveLimit, effectiveOffset, filter)
	if err != nil {
		writeJSON(stdout, failureResponse{Ref: ref, Head: refHash, Errors: []Error{errorObject("list_commits_failed", err.Error())}}, *compact)
		return 1
	}

	if len(projection) > 0 {
		projected := jsonProjectedCommits(commits, projection)
		writeJSON(stdout, ProjectedListResponse{OK: true, Ref: ref, Head: refHash, Branch: branch, Total: total, Limit: effectiveLimit, Offset: effectiveOffset, Remaining: remaining, Truncated: truncated, Commits: projected}, *compact)
		return 0
	}
	writeJSON(stdout, ListResponse{OK: true, Ref: ref, Head: refHash, Branch: branch, Total: total, Limit: effectiveLimit, Offset: effectiveOffset, Remaining: remaining, Truncated: truncated, Commits: jsonCommits(commits, includeStats)}, *compact)
	return 0
}

func listWindow(total int, limit int, offset int, all bool) (effectiveLimit int, effectiveOffset int, remaining int, truncated bool) {
	if all {
		return 0, 0, 0, false
	}
	skip := 0
	if offset > 0 {
		skip = min(offset, total)
		effectiveOffset = skip
	}
	visible := total - skip
	capped := visible
	if limit > 0 && visible > limit {
		capped = limit
		effectiveLimit = limit
	}
	remaining = total - skip - capped
	truncated = remaining > 0
	return effectiveLimit, effectiveOffset, remaining, truncated
}

type listFilterError struct {
	code    string
	message string
}

func buildListFilter(date string, dateRange string, since string, until string, author string, email string) (gitops.LogFilter, *listFilterError) {
	filter := gitops.LogFilter{Author: strings.TrimSpace(author), Email: strings.TrimSpace(email)}
	if _, err := filter.EmailPattern(); err != nil {
		return filter, &listFilterError{code: "invalid_email_filter", message: err.Error()}
	}
	if strings.TrimSpace(date) != "" && strings.TrimSpace(dateRange) != "" {
		return filter, &listFilterError{code: "invalid_date_filter", message: "--date and --date-range cannot be combined"}
	}
	if strings.TrimSpace(date) != "" && (strings.TrimSpace(since) != "" || strings.TrimSpace(until) != "") {
		return filter, &listFilterError{code: "invalid_date_filter", message: "--date cannot be combined with --since/--after/--until/--before"}
	}
	if strings.TrimSpace(dateRange) != "" && (strings.TrimSpace(since) != "" || strings.TrimSpace(until) != "") {
		return filter, &listFilterError{code: "invalid_date_filter", message: "--date-range cannot be combined with --since/--after/--until/--before"}
	}

	if strings.TrimSpace(date) != "" {
		start, end, err := dayRange(strings.TrimSpace(date))
		if err != nil {
			return filter, &listFilterError{code: "invalid_date", message: err.Error()}
		}
		filter.Since = start
		filter.Before = end
		return filter, nil
	}
	if strings.TrimSpace(dateRange) != "" {
		start, end, err := parseDateRange(strings.TrimSpace(dateRange))
		if err != nil {
			return filter, &listFilterError{code: "invalid_date_range", message: err.Error()}
		}
		filter.Since = start
		filter.Before = end
		return filter, nil
	}
	filter.Since = strings.TrimSpace(since)
	filter.Before = normalizeUntil(strings.TrimSpace(until))
	return filter, nil
}

func dayRange(value string) (string, string, error) {
	day, err := time.Parse("2006-01-02", value)
	if err != nil {
		return "", "", fmt.Errorf("date %q must use YYYY-MM-DD", value)
	}
	return day.Format(time.RFC3339), day.AddDate(0, 0, 1).Format(time.RFC3339), nil
}

func parseDateRange(value string) (string, string, error) {
	parts := strings.Split(value, "..")
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return "", "", fmt.Errorf("date range %q must use YYYY-MM-DD..YYYY-MM-DD", value)
	}
	start, _, err := dayRange(strings.TrimSpace(parts[0]))
	if err != nil {
		return "", "", err
	}
	_, end, err := dayRange(strings.TrimSpace(parts[1]))
	if err != nil {
		return "", "", err
	}
	return start, end, nil
}

func normalizeUntil(value string) string {
	if _, end, err := dayRange(value); err == nil {
		return end
	}
	return value
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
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

func planErrorObject(err *gitops.PlanError) Error {
	out := Error{Code: err.Code, Message: err.Message}
	if !err.Hash.IsZero() {
		out.Hash = strings.ToLower(err.Hash.String())
	}
	return out
}

func runBackups(args []string, stdout io.Writer, stderr io.Writer) int {
	fs := flag.NewFlagSet("backups", flag.ContinueOnError)
	repoPath := fs.String("path", ".", "path to git repository")
	_ = fs.Bool("json", true, "emit JSON")
	compact := fs.Bool("compact", false, "emit JSON on a single line")
	if status, done := parseFlags(fs, args, stdout, nil); done {
		return status
	}

	repo, err := gitops.Open(*repoPath)
	if err != nil {
		writeJSON(stdout, failureResponse{Errors: []Error{errorObject("open_repository_failed", err.Error())}}, *compact)
		return 1
	}
	rewriter := gitops.NewHistoryRewriter(repo)
	backups, err := rewriter.ListBackups()
	if err != nil {
		writeJSON(stdout, failureResponse{Errors: []Error{errorObject("list_backups_failed", err.Error())}}, *compact)
		return 1
	}

	writeJSON(stdout, BackupsResponse{OK: true, Backups: backupEntries(backups)}, *compact)
	return 0
}

func runRestore(args []string, stdout io.Writer, stderr io.Writer) int {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	repoPath := fs.String("path", ".", "path to git repository")
	yes := fs.Bool("yes", false, "confirm history rewrite")
	force := fs.Bool("force", false, "also reset branches that moved or were deleted after the backup")
	backupArg := fs.String("backup", "", "backup name or full ref to restore")
	refArg := fs.String("ref", "", "branch to checkout after restore")
	_ = fs.Bool("json", true, "emit JSON")
	compact := fs.Bool("compact", false, "emit JSON on a single line")
	if status, done := parseFlags(fs, args, stdout, nil); done {
		return status
	}

	if !*yes {
		writeJSON(stdout, RestoreResponse{OK: false, Errors: []Error{errorObject("confirmation_required", "restore requires --yes")}}, *compact)
		return 1
	}

	repo, err := gitops.Open(*repoPath)
	if err != nil {
		writeJSON(stdout, RestoreResponse{OK: false, Errors: []Error{errorObject("open_repository_failed", err.Error())}}, *compact)
		return 1
	}
	rewriter := gitops.NewHistoryRewriter(repo)

	backupPrefix, backupErr := resolveBackupPrefix(rewriter, *backupArg)
	if backupErr != nil {
		writeJSON(stdout, RestoreResponse{OK: false, Errors: []Error{errorObject(backupErr.code, backupErr.message)}}, *compact)
		return 1
	}
	if *refArg != "" {
		branches, err := repo.ListBranches()
		if err != nil || !containsString(branches, *refArg) {
			writeJSON(stdout, RestoreResponse{OK: false, BackupRef: backupPrefix, Errors: []Error{errorObject("ref_not_checked_out", fmt.Sprintf("branch %q does not exist; nothing was restored", *refArg))}}, *compact)
			return 1
		}
	}

	restored, err := rewriter.RestoreFromBackup(backupPrefix, *force)
	if err != nil {
		writeJSON(stdout, RestoreResponse{OK: false, BackupRef: backupPrefix, Errors: []Error{errorObject("restore_failed", err.Error())}}, *compact)
		return 1
	}
	warnings := make([]Warning, 0, len(restored.Skipped))
	for _, ref := range restored.Skipped {
		warnings = append(warnings, Warning{Code: "branch_not_restored", Message: ref.Ref + " was not restored: " + ref.Reason})
	}
	if len(restored.Restored) == 0 {
		writeJSON(stdout, RestoreResponse{OK: false, BackupRef: backupPrefix, Warnings: warnings, Errors: []Error{errorObject("nothing_restored", "no branch of the backup was restored; see warnings")}}, *compact)
		return 1
	}

	if *refArg != "" {
		if err := repo.SwitchBranch(*refArg); err != nil {
			writeJSON(stdout, RestoreResponse{OK: false, BackupRef: backupPrefix, UndoBackupRef: restored.UndoBackup, RestoredRefs: restored.Restored, Warnings: warnings, Errors: []Error{errorObject("ref_not_checked_out", err.Error())}}, *compact)
			return 1
		}
	}

	writeJSON(stdout, RestoreResponse{OK: true, BackupRef: backupPrefix, UndoBackupRef: restored.UndoBackup, RestoredRefs: restored.Restored, Warnings: warnings}, *compact)
	return 0
}

func toolHelp() HelpResponse {
	exampleMessage := "new commit message"
	exampleAdjustment := "+10h"
	exampleDays := 10
	exampleTotalHours := 44.0
	examplePerDayHours := 6.0
	return HelpResponse{
		OK:          true,
		Name:        "git-backtrack tool mode",
		Description: "JSON interface for inspecting, validating, and applying git history rewrite plans without driving the TUI.",
		Workflow: []string{
			"Run list --json to discover the current ref, expected_head, and commit hashes. The newest 5 commits are returned by default; use --offset to paginate, --stats for additions/deletions, --date/--date-range/--author/--email to filter, or --all (or --limit 0) when older commits are needed.",
			"Create a version 1 plan using hash values from list output or unambiguous hash prefixes.",
			"Run validate --plan plan.json --json and inspect ok/errors/resolved_operations.",
			"Run apply --plan plan.json --json --yes only after validation succeeds and the user wants to rewrite history.",
		},
		Commands: []CommandHelp{
			{Name: "help", Usage: "git-backtrack help --json", Description: "Print this machine-readable tool contract.", Flags: []string{"--json", "--compact"}},
			{Name: "list", Usage: "git-backtrack list --path . --json [--ref main] [--limit N] [--offset N] [--date YYYY-MM-DD] [--date-range YYYY-MM-DD..YYYY-MM-DD] [--author PATTERN] [--email PATTERN] [--stats] [--fields hash,author_date,...] [--all]", Description: "List commits reachable from a ref, newest first in topological order, and return current head metadata. --ref takes what git takes: a branch, tag (annotated tags are peeled), remote branch, hash or revision such as HEAD~2; a local branch wins over a tag of the same name. Only commits reachable from the ref you name are returned; backup refs appear only when explicitly named via --ref. Defaults to the 5 newest commits; a bare number is shorthand for --limit. Pass --offset to skip newer ones, date/author filters to narrow results (--author is a git regular expression matched against \"Name <email>\", --email a case-insensitive regular expression matched against the email alone; given together a commit must match both), --stats for additions/deletions, --fields to project only the keys you need (smaller responses), or --all / --limit 0 for every reachable commit.", Flags: []string{"--path <repo>", "--ref <revision>", "--limit <n>", "--offset <n>", "--date <yyyy-mm-dd>", "--date-range <yyyy-mm-dd..yyyy-mm-dd>", "--since <date>", "--after <date>", "--until <date>", "--before <date>", "--author <pattern>", "--email <pattern>", "--mail <pattern>", "--stats", "--fields <name,name>", "--all", "--json", "--compact"}},
			{Name: "validate", Usage: "git-backtrack validate --path . --plan plan.json --json", Description: "Validate a rewrite plan and return normalized resolved operations. The whole rewrite is replayed in memory (no commit is written, no ref moves), so replay conflicts and structural problems are reported here; this may leave unreferenced tree objects that git gc prunes.", Flags: []string{"--path <repo>", "--plan <file>", "--json", "--compact"}},
			{Name: "apply", Usage: "git-backtrack apply --path . --plan plan.json --json --yes [--allow-unsigned]", Description: "Validate then apply a rewrite plan to the plan's local branch (it does not have to be checked out; if it is, the index and working tree follow). Requires --yes and creates a backup for real rewrites. Other local branches whose tip is a rewritten commit move along. Rewritten commits are signed per git config (commit.gpgsign, user.signingkey, gpg.format) or per-email keys from `git-backtrack auth set`; if a required signature cannot be made, apply fails with signing_failed and no ref moves. --allow-unsigned instead leaves commits whose author has no key unsigned and reports them as unsigned_commit warnings.", Flags: []string{"--path <repo>", "--plan <file>", "--json", "--compact", "--yes", "--allow-unsigned"}},
			{Name: "backups", Usage: "git-backtrack backups --path . --json", Description: "List all backups, oldest first. kind is rewrite for backups taken by apply and restore for the undo backups taken by restore.", Flags: []string{"--path <repo>", "--json", "--compact"}},
			{Name: "restore", Usage: "git-backtrack restore --path . --json --yes [--backup <name-or-ref>] [--force] [--ref <branch>]", Description: "Set the branches a backup holds back to their backed-up commits, in one atomic transaction. Requires --yes. Defaults to the latest rewrite backup when --backup is omitted. A branch is only reset while it still points where the rewrite left it; branches that got new commits, were reset or deleted after the backup are skipped with branch_not_restored unless --force is given. Every restore that moves a branch first saves the moved branches as a restore backup (undo_backup_ref); restoring that backup undoes the restore. Fails with nothing_restored when no branch of the backup could be restored.", Flags: []string{"--path <repo>", "--json", "--compact", "--yes", "--backup <name-or-ref>", "--force", "--ref <branch>"}},
		},
		HashRules: HashRules{
			MinimumPrefixLength: minHashPrefixLength,
			Accepted:            []string{"full 40-character hex commit hashes reachable from the selected ref", "hex hash prefixes of at least 7 characters that match exactly one reachable commit"},
			Rejected:            []string{"ambiguous prefixes", "prefixes shorter than 7 characters", "non-hex strings", "hashes not reachable from the selected ref"},
		},
		PlanSchema: PlanSchema{
			Version:      "integer, required, must be 1",
			Ref:          "string, required, a local branch, e.g. refs/heads/main or main",
			ExpectedHead: "string, required, full 40-character head hash from list output",
			Operations:   "array, required, contains edit/drop/fold/smart_adjust/distribute operations; an empty array is a no-op plan",
		},
		OperationSchemas: []OperationSchema{
			{Op: "edit", Required: []string{"op", "hash"}, Optional: []string{"author_name", "author_email", "author_date", "committer_date", "message"}, Description: "Edit metadata/message for one commit. author_name and author_email must be supplied together; they must be non-empty and free of <, >, line breaks and NUL bytes (invalid_author_identity), and surrounding whitespace is dropped. The committer name and email follow the new author only when the original commit was committed by its author; a commit someone else committed keeps its committer. Dates must be RFC3339 and not before 1970-01-01 (invalid_author_date, invalid_committer_date). When author_date changes without committer_date, the committer date is set to author date plus a deterministic 60-150s offset derived from the original hash; an explicit committer_date overrides that."},
			{Op: "drop", Required: []string{"op", "hash"}, Description: "Drop one commit; every descendant is replayed without its change, including across merges. Dropping the root makes its child the new root. Dropping a merge commit removes everything it merged in (merge_dropped warning); a merge whose merged-in commits are all dropped disappears (merge_emptied warning)."},
			{Op: "fold", Required: []string{"op", "hashes", "anchor"}, Description: "Fold multiple commits into one at the position of the oldest member. hashes must contain at least two non-merge commits on one line of history (each an ancestor of the next, merges in between are fine); anchor must be one of hashes and provides author/date/message metadata."},
			{Op: "smart_adjust", Required: []string{"op", "hashes", "adjustment"}, Description: "Adjust selected commit author dates with the same weighted distribution as the TUI smart adjust field. adjustment accepts +10h, -30m, 1d, or compound values like 1h +30m."},
			{Op: "distribute", Required: []string{"op", "hashes", "days", "total_hours"}, Optional: []string{"per_day_hours", "start_date"}, Description: "Spread selected commits across business days: total_hours of effort is allocated by commit weight and filled sequentially into per-day working windows (default 8h/day, 09:00 start), skipping weekends; effort crossing a window boundary carries into the next working window, so realized effort sums to total_hours. start_date (YYYY-MM-DD) defaults to the oldest selected commit's date. Fails with schedule_capacity_exceeded when total_hours exceeds days x per_day_hours."},
		},
		ExamplePlan: Plan{
			Version:      planVersion,
			Ref:          "refs/heads/main",
			ExpectedHead: "0123456789abcdef0123456789abcdef01234567",
			Operations: []PlanOperation{
				{Op: "edit", Hash: "89abcde", Message: &exampleMessage},
				{Op: "drop", Hash: "fedcba9876543210fedcba9876543210fedcba98"},
				{Op: "fold", Hashes: []string{"1111111", "2222222"}, Anchor: "2222222"},
				{Op: "smart_adjust", Hashes: []string{"3333333", "4444444", "5555555"}, Adjustment: &exampleAdjustment},
				{Op: "distribute", Hashes: []string{"6666666", "7777777"}, Days: &exampleDays, TotalHours: &exampleTotalHours, PerDayHours: &examplePerDayHours},
			},
		},
		ResponseShapes: map[string]string{
			"list":     "{ok, ref, head, branch, total, limit, offset, remaining, truncated, commits[], errors[]}; with --fields each commit object contains only the requested keys",
			"validate": "{ok, ref, head, summary{commits_affected, commits_rewritten, dates_changed, before{min,max}, after{min,max}}, resolved_operations[], warnings[], errors[]}",
			"apply":    "{ok, ref, head (pre-rewrite tip), new_head (tip after rewrite), summary, backup_ref, changed_refs{old_hash: new_hash, a dropped commit maps to the commit now in its place and a dropped root to \"\"}, updated_refs[], warnings[], errors[]}",
			"backups":  "{ok, backups[{name, ref, kind, created_at}], errors[]}",
			"restore":  "{ok, backup_ref, undo_backup_ref, restored_refs[], warnings[], errors[]}",
			"failure":  "{ok: false, ref?, head?, errors[]} for invocation errors (unknown_command, invalid_flag) and whenever list or backups fail",
		},
		ErrorCodes: []string{
			"ambiguous_hash",
			"apply_failed",
			"author_identity_incomplete",
			"backup_not_found",
			"branch_checked_out_elsewhere",
			"confirmation_required",
			"count_commits_failed",
			"detached_head",
			"duplicate_operation",
			"empty_history",
			"expected_head_mismatch",
			"fold_anchor_not_in_group",
			"fold_contains_merge",
			"fold_group_inconsistent",
			"fold_not_linear",
			"fold_requires_multiple_commits",
			"hash_not_found",
			"hash_not_reachable",
			"invalid_adjustment",
			"invalid_author_date",
			"invalid_author_identity",
			"invalid_committer_date",
			"invalid_date",
			"invalid_date_filter",
			"invalid_date_range",
			"invalid_days",
			"invalid_distribute_schedule",
			"invalid_email_filter",
			"invalid_field",
			"invalid_flag",
			"invalid_hash",
			"invalid_per_day_hours",
			"invalid_start_date",
			"invalid_total_hours",
			"list_backups_failed",
			"list_commits_failed",
			"missing_expected_head",
			"missing_hash",
			"missing_operations",
			"missing_plan",
			"missing_ref",
			"no_backups_found",
			"nothing_restored",
			"open_repository_failed",
			"operation_in_progress",
			"plan_failed",
			"read_plan_failed",
			"ref_not_branch",
			"ref_not_checked_out",
			"replay_conflict",
			"resolve_ref_failed",
			"restore_failed",
			"schedule_capacity_exceeded",
			"shallow_boundary",
			"signing_failed",
			"smart_adjust_requires_multiple_commits",
			"unknown_command",
			"unknown_operation",
			"unsupported_plan_version",
		},
		WarningCodes: []string{
			"branch_not_moved",
			"branch_not_restored",
			"committer_matches_author",
			"date_after_child",
			"date_before_parent",
			"empty_edit",
			"merge_dropped",
			"merge_emptied",
			"tag_not_moved",
			"unsigned_commit",
		},
		ExitCodes: map[string]string{
			"0": "success (ok is true)",
			"1": "the request was understood but refused or failed: plan errors, replay conflicts, missing --yes, repository or git failures",
			"2": "invalid invocation: unknown command, unknown flag or malformed flag value, unexpected argument, missing or unreadable --plan file, malformed plan JSON, invalid list filter or field",
		},
		SafetyNotes: []string{
			"apply refuses to run without --yes.",
			"apply validates the plan, including a full in-memory replay, before rewriting history.",
			"apply rewrites the plan's local branch; a detached HEAD, a non-branch ref, a branch checked out in another worktree, a merge, cherry-pick, revert, rebase or bisect in progress on the branch in any worktree (operation_in_progress), and changes to the boundary commits of a shallow clone, whose parents are missing (shallow_boundary), are refused.",
			"apply moves every ref in one atomic transaction (recorded in the reflog) that also records a backup: refs/backtrack-backup/<name>/<branch> holds each moved branch's old commit and refs/backtrack-rewritten/<name>/<branch> its new one. Either all branches move and the backup exists, or nothing changes.",
			"restore only resets branches that still point where the rewrite left them unless --force is given, and saves the branches it moves as an undo backup first.",
			"Replays never run git hooks and keep commit messages byte for byte.",
			"Tags are never moved; tag_not_moved warns when a tag points at a rewritten commit.",
			"restore refuses to run without --yes.",
			"No-op plans return ok without creating a backup.",
			"Rewritten commits are re-signed: per-email key first, else user.signingkey when commit.gpgsign is on (only for user.email or the key's own UIDs). A required signature that cannot be produced aborts apply with signing_failed before any ref moves.",
			"After apply, verify signatures with: git log --format='%h %G? %s' <old_base>..HEAD (expect G).",
			"Date-ordering warnings compare post-plan dates along post-plan parent edges: dropped commits give way to their first parent and a fold carries its anchor's date at its oldest member's position.",
			"Rewrites that change an author date without committer_date set the committer date 60-150s after the author date (deterministic per commit), so author and committer dates never come out identical.",
		},
		RecommendedSequence: []string{
			"git-backtrack help --json",
			"git-backtrack list --path . --json --ref main",
			"write plan.json using ref/head/hash data from list output",
			"git-backtrack validate --path . --plan plan.json --json",
			"git-backtrack apply --path . --plan plan.json --json --yes",
			"git-backtrack backups --path . --json",
			"git-backtrack restore --path . --json --yes --backup <name>",
		},
	}
}

func validatePlanFromPath(repoPath string, planPath string) (validationResult, int) {
	var result validationResult
	if planPath == "" {
		result.errors = append(result.errors, errorObject("missing_plan", "--plan is required"))
		return result, 2
	}
	plan, err := readPlan(planPath)
	if err != nil {
		result.errors = append(result.errors, errorObject("read_plan_failed", err.Error()))
		return result, 2
	}
	repo, err := gitops.Open(repoPath)
	if err != nil {
		result.errors = append(result.errors, errorObject("open_repository_failed", err.Error()))
		return result, 1
	}
	result = validatePlan(repo, plan)
	if len(result.errors) > 0 {
		return result, 1
	}
	return result, 0
}

func validatePlan(repo *gitops.Repository, plan Plan) validationResult {
	result := validationResult{plan: plan}
	if plan.Version != planVersion {
		result.errors = append(result.errors, errorObject("unsupported_plan_version", fmt.Sprintf("plan version must be %d", planVersion)))
	}
	if strings.TrimSpace(plan.Ref) == "" {
		result.errors = append(result.errors, errorObject("missing_ref", "plan ref is required"))
	}
	if strings.TrimSpace(plan.ExpectedHead) == "" {
		result.errors = append(result.errors, errorObject("missing_expected_head", "plan expected_head is required"))
	}
	if plan.Operations == nil {
		result.errors = append(result.errors, errorObject("missing_operations", "plan operations is required (an empty array is a no-op plan)"))
	}
	if len(result.errors) > 0 {
		return result
	}

	ref, head, _, err := resolveRef(repo, plan.Ref)
	result.ref = ref
	result.head = head
	if err != nil {
		result.errors = append(result.errors, errorObject("resolve_ref_failed", err.Error()))
		return result
	}
	if !isFullHash(plan.ExpectedHead) || strings.ToLower(plan.ExpectedHead) != head {
		result.errors = append(result.errors, Error{Code: "expected_head_mismatch", Message: "ref moved since plan was created", Hash: plan.ExpectedHead})
	}

	commits, err := repo.ListCommitsTopo(ref, false)
	if err != nil {
		result.errors = append(result.errors, errorObject("list_commits_failed", err.Error()))
		return result
	}
	result.commits = commits
	resolver := newHashResolver(commits)
	loadStats := func(hashes []string) error { return loadSelectedStats(repo, commits, hashes) }

	changes, resolved, warnings, errors := resolveOperations(plan.Operations, resolver, commits, loadStats)
	result.changes = changes
	result.resolved = resolved
	result.warnings = warnings
	result.errors = append(result.errors, errors...)
	if len(result.errors) > 0 {
		return result
	}

	// The engine replays the whole plan without writing commits or moving
	// refs, so structural problems and replay conflicts surface here rather
	// than halfway through apply.
	rewrite, err := gitops.NewHistoryRewriter(repo).PlanBranch(plumbing.ReferenceName(ref), changes)
	if err != nil {
		result.errors = append(result.errors, planErrors(err)...)
		return result
	}
	result.rewrite = rewrite
	result.warnings = append(result.warnings, validateDateOrdering(changes, commits)...)
	result.warnings = append(result.warnings, rewriteWarnings(rewrite)...)
	summary := buildPlanSummary(changes, commits)
	summary.CommitsRewritten = rewrite.Rewritten()
	result.summary = &summary
	return result
}

// planErrors converts an engine refusal into tool errors, one per problem.
func planErrors(err error) []Error {
	var planErrs gitops.PlanErrors
	if errors.As(err, &planErrs) {
		out := make([]Error, 0, len(planErrs))
		for _, planErr := range planErrs {
			out = append(out, planErrorObject(planErr))
		}
		return out
	}
	var conflict *gitops.ConflictError
	if errors.As(err, &conflict) {
		return []Error{{Code: "replay_conflict", Message: err.Error(), Hash: strings.ToLower(conflict.Commit.String())}}
	}
	return []Error{errorObject("plan_failed", err.Error())}
}

// rewriteWarnings reports side effects of a valid plan that are easy to miss.
func rewriteWarnings(plan *gitops.RewritePlan) []Warning {
	var warnings []Warning
	for _, hash := range sortedHashes(mapKeys(plan.DroppedMerges)) {
		warnings = append(warnings, Warning{Code: "merge_dropped", Message: fmt.Sprintf("dropping this merge also removes the %d commit(s) it merged in from %s", plan.DroppedMerges[hash], plan.Branch.Short()), Hash: strings.ToLower(hash.String())})
	}
	for _, hash := range sortedHashes(plan.EmptiedMerges) {
		warnings = append(warnings, Warning{Code: "merge_emptied", Message: "after the rewrite one parent of this merge already contains the other, so there is nothing left to merge and the merge commit is removed", Hash: strings.ToLower(hash.String())})
	}
	tags := make([]string, 0, len(plan.TagsOnRewritten))
	for tag := range plan.TagsOnRewritten {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	for _, tag := range tags {
		warnings = append(warnings, Warning{Code: "tag_not_moved", Message: tag + " points at a rewritten commit and keeps pointing at the old history", Hash: strings.ToLower(plan.TagsOnRewritten[tag].String())})
	}
	warnings = append(warnings, skippedRefWarnings(plan.SkippedRefs)...)
	return warnings
}

func skippedRefWarnings(skipped []gitops.SkippedRef) []Warning {
	warnings := make([]Warning, 0, len(skipped))
	for _, ref := range skipped {
		warnings = append(warnings, Warning{Code: "branch_not_moved", Message: ref.Ref + " was left on the old history: " + ref.Reason})
	}
	return warnings
}

func mapKeys(values map[plumbing.Hash]int) []plumbing.Hash {
	keys := make([]plumbing.Hash, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	return keys
}

func sortedHashes(hashes []plumbing.Hash) []plumbing.Hash {
	sorted := append([]plumbing.Hash(nil), hashes...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].String() < sorted[j].String() })
	return sorted
}

// loadSelectedStats fills in additions/deletions for the given commits only;
// smart_adjust and distribute weigh commits by size, nothing else needs it.
func loadSelectedStats(repo *gitops.Repository, commits []gitops.CommitInfo, hashes []string) error {
	wanted := make(map[string]bool, len(hashes))
	for _, hash := range hashes {
		wanted[strings.ToLower(hash)] = true
	}
	var load []plumbing.Hash
	for _, commit := range commits {
		if wanted[commit.Hash.String()] && !commit.StatsLoaded {
			load = append(load, commit.Hash)
		}
	}
	if len(load) == 0 {
		return nil
	}
	stats, err := repo.LoadCommitStats(load)
	if err != nil {
		return err
	}
	for i := range commits {
		if stat, ok := stats[commits[i].Hash]; ok {
			commits[i].Additions = stat.Additions
			commits[i].Deletions = stat.Deletions
			commits[i].StatsLoaded = true
		}
	}
	return nil
}

func resolveOperations(operations []PlanOperation, resolver hashResolver, commits []gitops.CommitInfo, loadStats func([]string) error) ([]gitops.ForgeChange, []PlanOperation, []Warning, []Error) {
	var changes []gitops.ForgeChange
	var resolved []PlanOperation
	var warnings []Warning
	var errorsOut []Error
	seen := make(map[string]string)

	for _, op := range operations {
		switch strings.ToLower(op.Op) {
		case "edit":
			hash, errs := resolver.resolve(op.Hash)
			errorsOut = append(errorsOut, errs...)
			if hash == "" {
				continue
			}
			if previous := seenOperation(seen, hash, "edit"); previous != "" {
				errorsOut = append(errorsOut, Error{Code: "duplicate_operation", Message: fmt.Sprintf("commit already has %s operation", previous), Hash: hash})
				continue
			}
			change, warning, err := editChange(hash, op)
			if err != nil {
				errorsOut = append(errorsOut, *err)
				continue
			}
			if warning != nil {
				warnings = append(warnings, *warning)
			}
			if change.HasChanges() {
				changes = append(changes, change)
			}
			resolved = append(resolved, resolvedEditOperation(hash, op))

		case "drop":
			hash, errs := resolver.resolve(op.Hash)
			errorsOut = append(errorsOut, errs...)
			if hash == "" {
				continue
			}
			if previous := seenOperation(seen, hash, "drop"); previous != "" {
				errorsOut = append(errorsOut, Error{Code: "duplicate_operation", Message: fmt.Sprintf("commit already has %s operation", previous), Hash: hash})
				continue
			}
			changes = append(changes, gitops.ForgeChange{OriginalHash: plumbing.NewHash(hash), Operation: gitops.ForgeDrop})
			resolved = append(resolved, PlanOperation{Op: "drop", Hash: hash})

		case "fold":
			if len(op.Hashes) < 2 {
				errorsOut = append(errorsOut, errorObject("fold_requires_multiple_commits", "fold requires at least two hashes"))
				continue
			}
			resolvedHashes := make([]string, 0, len(op.Hashes))
			for _, value := range op.Hashes {
				hash, errs := resolver.resolve(value)
				errorsOut = append(errorsOut, errs...)
				if hash != "" {
					resolvedHashes = append(resolvedHashes, hash)
				}
			}
			anchor := op.Anchor
			if anchor == "" && len(resolvedHashes) > 0 {
				anchor = resolvedHashes[0]
			}
			resolvedAnchor, errs := resolver.resolve(anchor)
			errorsOut = append(errorsOut, errs...)
			if len(resolvedHashes) != len(op.Hashes) || resolvedAnchor == "" {
				continue
			}
			if !containsString(resolvedHashes, resolvedAnchor) {
				errorsOut = append(errorsOut, Error{Code: "fold_anchor_not_in_group", Message: "fold anchor must be part of hashes", Hash: resolvedAnchor})
				continue
			}
			group := make([]plumbing.Hash, 0, len(resolvedHashes))
			for _, hash := range resolvedHashes {
				if previous := seenOperation(seen, hash, "fold"); previous != "" {
					errorsOut = append(errorsOut, Error{Code: "duplicate_operation", Message: fmt.Sprintf("commit already has %s operation", previous), Hash: hash})
					continue
				}
				group = append(group, plumbing.NewHash(hash))
			}
			if len(group) != len(resolvedHashes) {
				continue
			}
			anchorHash := plumbing.NewHash(resolvedAnchor)
			for _, hash := range group {
				changes = append(changes, gitops.ForgeChange{OriginalHash: hash, Operation: gitops.ForgeCombine, CombineGroup: group, CombineAnchor: anchorHash})
			}
			resolved = append(resolved, PlanOperation{Op: "fold", Hashes: resolvedHashes, Anchor: resolvedAnchor})

		case "smart_adjust":
			if len(op.Hashes) < 2 {
				errorsOut = append(errorsOut, errorObject("smart_adjust_requires_multiple_commits", "smart_adjust requires at least two hashes"))
				continue
			}
			if op.Adjustment == nil || strings.TrimSpace(*op.Adjustment) == "" {
				errorsOut = append(errorsOut, errorObject("invalid_adjustment", "smart_adjust adjustment is required"))
				continue
			}
			adjustment, ok := parseToolDuration(*op.Adjustment)
			if !ok {
				errorsOut = append(errorsOut, errorObject("invalid_adjustment", "adjustment must be a signed duration like +10h, -30m, or 1d"))
				continue
			}

			resolvedHashes := make([]string, 0, len(op.Hashes))
			for _, value := range op.Hashes {
				hash, errs := resolver.resolve(value)
				errorsOut = append(errorsOut, errs...)
				if hash != "" {
					resolvedHashes = append(resolvedHashes, hash)
				}
			}
			if len(resolvedHashes) != len(op.Hashes) {
				continue
			}
			duplicate := false
			for _, hash := range resolvedHashes {
				if previous := seenOperation(seen, hash, "smart_adjust"); previous != "" {
					errorsOut = append(errorsOut, Error{Code: "duplicate_operation", Message: fmt.Sprintf("commit already has %s operation", previous), Hash: hash})
					duplicate = true
				}
			}
			if duplicate {
				continue
			}

			if err := loadStats(resolvedHashes); err != nil {
				errorsOut = append(errorsOut, errorObject("list_commits_failed", err.Error()))
				continue
			}
			smartChanges := smartAdjustChanges(commits, resolvedHashes, adjustment)
			changes = append(changes, smartChanges...)
			resolved = append(resolved, PlanOperation{Op: "smart_adjust", Hashes: resolvedHashes, Adjustment: op.Adjustment})

		case "distribute":
			if len(op.Hashes) == 0 {
				errorsOut = append(errorsOut, errorObject("missing_hash", "distribute requires at least one hash"))
				continue
			}
			if op.TotalHours == nil || *op.TotalHours <= 0 {
				errorsOut = append(errorsOut, errorObject("invalid_total_hours", "distribute requires positive total_hours"))
				continue
			}
			if op.Days == nil || *op.Days < 1 {
				errorsOut = append(errorsOut, errorObject("invalid_days", "distribute requires days >= 1"))
				continue
			}
			if op.PerDayHours != nil && (*op.PerDayHours <= 0 || *op.PerDayHours > gitops.MaxDistributePerDayHours) {
				errorsOut = append(errorsOut, errorObject("invalid_per_day_hours", fmt.Sprintf("per_day_hours must be between 0 and %v", gitops.MaxDistributePerDayHours)))
				continue
			}
			if hasIntraListDuplicate(op.Hashes) {
				errorsOut = append(errorsOut, errorObject("duplicate_operation", "distribute hashes must be unique within the operation"))
				continue
			}
			var startDate *time.Time
			if op.StartDate != nil && strings.TrimSpace(*op.StartDate) != "" {
				parsed, err := time.Parse("2006-01-02", strings.TrimSpace(*op.StartDate))
				if err != nil {
					errorsOut = append(errorsOut, errorObject("invalid_start_date", "start_date must use YYYY-MM-DD"))
					continue
				}
				startDate = &parsed
			}

			resolvedHashes, distErrs := resolveHashList(op.Hashes, resolver)
			errorsOut = append(errorsOut, distErrs...)
			if len(resolvedHashes) != len(op.Hashes) {
				continue
			}
			if duplicateOp := findDuplicate(resolvedHashes, seen); duplicateOp != "" {
				errorsOut = append(errorsOut, Error{Code: "duplicate_operation", Message: fmt.Sprintf("commit already has %s operation", duplicateOp), Hash: resolvedHashes[0]})
				continue
			}

			if err := loadStats(resolvedHashes); err != nil {
				errorsOut = append(errorsOut, errorObject("list_commits_failed", err.Error()))
				continue
			}
			schedule := gitops.DistributeSchedule{
				Days:        *op.Days,
				PerDayHours: floatValueOr(op.PerDayHours),
				TotalHours:  *op.TotalHours,
				StartDate:   startDate,
			}
			dates, err := gitops.DistributeCommitDates(commits, resolvedHashes, schedule)
			if err != nil {
				if errors.Is(err, gitops.ErrScheduleCapacityExceeded) {
					errorsOut = append(errorsOut, errorObject("schedule_capacity_exceeded", err.Error()))
					continue
				}
				errorsOut = append(errorsOut, errorObject("invalid_distribute_schedule", err.Error()))
				continue
			}
			for _, commit := range commits {
				hash := strings.ToLower(commit.Hash.String())
				if !containsString(resolvedHashes, hash) {
					continue
				}
				newDate, ok := dates[hash]
				if !ok {
					continue
				}
				changes = append(changes, gitops.ForgeChange{OriginalHash: commit.Hash, NewDate: &newDate})
			}
			resolved = append(resolved, resolvedDistributeOperation(resolvedHashes, op))

		default:
			errorsOut = append(errorsOut, Error{Code: "unknown_operation", Message: fmt.Sprintf("unknown operation %q", op.Op)})
		}
	}
	return changes, resolved, warnings, errorsOut
}

func editChange(hash string, op PlanOperation) (gitops.ForgeChange, *Warning, *Error) {
	change := gitops.ForgeChange{OriginalHash: plumbing.NewHash(hash)}
	if (op.AuthorName == nil) != (op.AuthorEmail == nil) {
		toolErr := Error{Code: "author_identity_incomplete", Message: "author_name and author_email must be supplied together", Hash: hash}
		return change, nil, &toolErr
	}
	if op.AuthorName != nil && op.AuthorEmail != nil {
		// Surrounding whitespace is dropped, as git does for identities.
		author := gitops.AuthorInfo{Name: strings.TrimSpace(*op.AuthorName), Email: strings.TrimSpace(*op.AuthorEmail)}
		if err := author.Validate(); err != nil {
			toolErr := Error{Code: "invalid_author_identity", Message: err.Error(), Hash: hash}
			return change, nil, &toolErr
		}
		change.NewAuthor = &author
	}
	if op.AuthorDate != nil {
		parsed, err := time.Parse(time.RFC3339, *op.AuthorDate)
		if err != nil {
			toolErr := Error{Code: "invalid_author_date", Message: "author_date must be RFC3339", Hash: hash}
			return change, nil, &toolErr
		}
		change.NewDate = &parsed
	}
	if op.CommitterDate != nil {
		parsed, err := time.Parse(time.RFC3339, *op.CommitterDate)
		if err != nil {
			toolErr := Error{Code: "invalid_committer_date", Message: "committer_date must be RFC3339", Hash: hash}
			return change, nil, &toolErr
		}
		change.NewCommitterDate = &parsed
	}
	if op.Message != nil {
		change.NewMessage = *op.Message
	}
	if !change.HasChanges() {
		warning := Warning{Code: "empty_edit", Message: "edit operation does not change any fields", Hash: hash}
		return change, &warning, nil
	}
	if change.NewDate != nil && change.NewCommitterDate != nil && change.NewDate.Equal(*change.NewCommitterDate) {
		warning := Warning{
			Code:    "committer_matches_author",
			Message: "explicit committer_date equals author_date; the rewritten commit will carry identical author and committer dates, which real histories rarely do",
			Hash:    hash,
		}
		return change, &warning, nil
	}
	return change, nil, nil
}

func resolvedEditOperation(hash string, op PlanOperation) PlanOperation {
	return PlanOperation{Op: "edit", Hash: hash, AuthorName: op.AuthorName, AuthorEmail: op.AuthorEmail, AuthorDate: op.AuthorDate, CommitterDate: op.CommitterDate, Message: op.Message}
}

func resolvedDistributeOperation(hashes []string, op PlanOperation) PlanOperation {
	return PlanOperation{Op: "distribute", Hashes: hashes, Days: op.Days, PerDayHours: op.PerDayHours, TotalHours: op.TotalHours, StartDate: op.StartDate}
}

func resolveHashList(values []string, resolver hashResolver) ([]string, []Error) {
	resolved := make([]string, 0, len(values))
	var errs []Error
	for _, value := range values {
		hash, hashErrs := resolver.resolve(value)
		errs = append(errs, hashErrs...)
		if hash != "" {
			resolved = append(resolved, hash)
		}
	}
	return resolved, errs
}

// findDuplicate reports the operation already registered for any of the
// hashes, registering them otherwise.
func findDuplicate(hashes []string, seen map[string]string) string {
	for _, hash := range hashes {
		if previous := seenOperation(seen, hash, "distribute"); previous != "" {
			return previous
		}
	}
	return ""
}

// hasIntraListDuplicate reports duplicate hashes inside one operation's hash
// list (case-insensitive, trimmed).
func hasIntraListDuplicate(hashes []string) bool {
	set := make(map[string]bool, len(hashes))
	for _, hash := range hashes {
		key := strings.ToLower(strings.TrimSpace(hash))
		if set[key] {
			return true
		}
		set[key] = true
	}
	return false
}

// floatValueOr returns the per-day hours or 0 to let the gitops scheduler own
// the default.
func floatValueOr(value *float64) float64 {
	if value == nil || *value <= 0 {
		return 0
	}
	return *value
}

// hashResolver resolves full hashes and unique prefixes against the commits
// reachable from the plan's ref. Hashes are kept sorted so every prefix is a
// contiguous run found by binary search.
type hashResolver struct {
	sorted []string
}

func newHashResolver(commits []gitops.CommitInfo) hashResolver {
	sorted := make([]string, len(commits))
	for i, commit := range commits {
		sorted[i] = strings.ToLower(commit.Hash.String())
	}
	sort.Strings(sorted)
	return hashResolver{sorted: slices.Compact(sorted)}
}

func (r hashResolver) resolve(value string) (string, []Error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return "", []Error{errorObject("missing_hash", "hash is required")}
	}
	if !isHashPrefix(value) {
		return "", []Error{{Code: "invalid_hash", Message: fmt.Sprintf("hash must be %d to 40 hex characters", minHashPrefixLength), Hash: value}}
	}
	var matches []string
	for i := sort.SearchStrings(r.sorted, value); i < len(r.sorted) && strings.HasPrefix(r.sorted[i], value); i++ {
		matches = append(matches, r.sorted[i])
	}
	switch {
	case len(matches) == 0 && isFullHash(value):
		return "", []Error{{Code: "hash_not_reachable", Message: "hash is not reachable from selected ref", Hash: value}}
	case len(matches) == 0:
		return "", []Error{{Code: "hash_not_found", Message: "hash prefix does not match a reachable commit", Hash: value}}
	case len(matches) > 1:
		return "", []Error{{Code: "ambiguous_hash", Message: "hash prefix matches multiple reachable commits", Hash: value, Matches: matches}}
	}
	return matches[0], nil
}

func smartAdjustChanges(commits []gitops.CommitInfo, selectedHashes []string, timeToAdd time.Duration) []gitops.ForgeChange {
	adjustments := calculateSmartTimeAdjust(commits, selectedHashes, timeToAdd)
	if len(adjustments) == 0 {
		return nil
	}
	selected := make(map[string]bool, len(selectedHashes))
	for _, hash := range selectedHashes {
		selected[strings.ToLower(hash)] = true
	}
	changes := make([]gitops.ForgeChange, 0, len(adjustments))
	for _, commit := range commits {
		hash := strings.ToLower(commit.Hash.String())
		if !selected[hash] {
			continue
		}
		adjustment, ok := adjustments[hash]
		if !ok || adjustment == 0 {
			continue
		}
		newDate := commit.AuthorDate.Add(adjustment)
		changes = append(changes, gitops.ForgeChange{OriginalHash: commit.Hash, NewDate: &newDate})
	}
	return changes
}

func calculateSmartTimeAdjust(commits []gitops.CommitInfo, selectedHashes []string, timeToAdd time.Duration) map[string]time.Duration {
	selected := make(map[string]bool, len(selectedHashes))
	for _, hash := range selectedHashes {
		selected[hash] = true
	}
	return gitops.CalculateSmartTimeAdjust(commits, selected, timeToAdd)
}

func parseToolDuration(adjustment string) (time.Duration, bool) {
	adj := strings.TrimSpace(adjustment)
	if adj == "" {
		return 0, false
	}

	var total time.Duration
	i := 0
	for i < len(adj) {
		for i < len(adj) && adj[i] == ' ' {
			i++
		}
		if i >= len(adj) {
			break
		}

		sign := int64(1)
		if adj[i] == '-' {
			sign = -1
			i++
		} else if adj[i] == '+' {
			i++
		}
		for i < len(adj) && adj[i] == ' ' {
			i++
		}

		amountStart := i
		for i < len(adj) && adj[i] >= '0' && adj[i] <= '9' {
			i++
		}
		if amountStart == i {
			return 0, false
		}
		amount, err := strconv.ParseInt(adj[amountStart:i], 10, 64)
		if err != nil {
			return 0, false
		}

		unitStart := i
		for i < len(adj) && ((adj[i] >= 'a' && adj[i] <= 'z') || (adj[i] >= 'A' && adj[i] <= 'Z')) {
			i++
		}
		if unitStart == i {
			return 0, false
		}
		unitDuration, ok := toolDurationUnit(strings.ToLower(adj[unitStart:i]))
		if !ok {
			return 0, false
		}
		total += time.Duration(sign*amount) * unitDuration

		for i < len(adj) && adj[i] == ' ' {
			i++
		}
		if i < len(adj) && adj[i] != '+' && adj[i] != '-' && (adj[i] < '0' || adj[i] > '9') {
			return 0, false
		}
	}
	return total, true
}

func toolDurationUnit(unit string) (time.Duration, bool) {
	switch unit {
	case "s", "sec", "second", "seconds":
		return time.Second, true
	case "m", "min", "minute", "minutes":
		return time.Minute, true
	case "h", "hour", "hours":
		return time.Hour, true
	case "d", "day", "days":
		return 24 * time.Hour, true
	case "w", "week", "weeks":
		return 7 * 24 * time.Hour, true
	default:
		return 0, false
	}
}

func seenOperation(seen map[string]string, hash string, op string) string {
	if previous := seen[hash]; previous != "" {
		return previous
	}
	seen[hash] = op
	return ""
}

// resolveRef resolves --ref or a plan's ref like git does (see
// ResolveRevision): it returns the full ref name, or the commit hash for a
// revision that names no ref, the commit it points at, and the branch name
// when it is a local branch.
func resolveRef(repo *gitops.Repository, refArg string) (ref, head, branch string, err error) {
	name, commit, err := repo.ResolveRevision(strings.TrimSpace(refArg))
	if err != nil {
		return "", "", "", err
	}
	head = strings.ToLower(commit.String())
	if name == "" {
		name = head
	}
	if refName := plumbing.ReferenceName(name); refName.IsBranch() {
		branch = refName.Short()
	}
	return name, head, branch, nil
}

func readPlan(path string) (Plan, error) {
	var plan Plan
	data, err := os.ReadFile(path)
	if err != nil {
		return plan, err
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&plan); err != nil {
		return plan, err
	}
	if decoder.Decode(&struct{}{}) == nil {
		return plan, errors.New("plan contains multiple JSON values")
	}
	return plan, nil
}

// commitSubject returns the first line of a commit message. Shared by the
// default and projected list responses so both shapes stay identical.
func commitSubject(message string) string {
	return strings.Split(message, "\n")[0]
}

func jsonCommits(commits []gitops.CommitInfo, withStats bool) []Commit {
	out := make([]Commit, len(commits))
	for i, commit := range commits {
		parents := make([]string, len(commit.Parents))
		for j, parent := range commit.Parents {
			parents[j] = strings.ToLower(parent.String())
		}
		entry := Commit{
			Hash:        strings.ToLower(commit.Hash.String()),
			ShortHash:   commit.ShortHash,
			Parents:     parents,
			AuthorName:  commit.AuthorName,
			AuthorEmail: commit.AuthorEmail,
			AuthorDate:  commit.AuthorDate.Format(time.RFC3339),
			Subject:     commitSubject(commit.Message),
			Message:     commit.Message,
		}
		if withStats {
			additions := commit.Additions
			deletions := commit.Deletions
			entry.Additions = &additions
			entry.Deletions = &deletions
		}
		out[i] = entry
	}
	return out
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

const backupRefPrefix = "refs/backtrack-backup/"

func backupEntries(backups []string) []BackupEntry {
	entries := make([]BackupEntry, 0, len(backups))
	for _, backup := range backups {
		name := strings.TrimPrefix(backup, backupRefPrefix)
		entry := BackupEntry{Name: name, Ref: backup, Kind: "rewrite"}
		if gitops.IsRestoreBackup(backup) {
			entry.Kind = "restore"
		}
		stamp := name
		if len(stamp) > len("20060102-150405") {
			stamp = stamp[:len("20060102-150405")]
		}
		if parsed, err := time.ParseInLocation("20060102-150405", stamp, time.Local); err == nil {
			entry.CreatedAt = parsed.UTC().Format(time.RFC3339)
		}
		entries = append(entries, entry)
	}
	return entries
}

type backupResolveError struct {
	code    string
	message string
}

func (e *backupResolveError) Error() string {
	return e.message
}

// resolveBackupPrefix resolves a user-supplied backup identifier (bare name,
// full ref, or full ref with branch suffix) to the canonical backup prefix
// refs/backtrack-backup/<name> and validates it exists in the repository.
func resolveBackupPrefix(rewriter *gitops.HistoryRewriter, backupArg string) (string, *backupResolveError) {
	backups, err := rewriter.ListBackups()
	if err != nil {
		return "", &backupResolveError{code: "list_backups_failed", message: err.Error()}
	}
	if len(backups) == 0 {
		return "", &backupResolveError{code: "no_backups_found", message: "no backtrack backups exist in this repository"}
	}

	backupSet := make(map[string]bool, len(backups))
	for _, backup := range backups {
		backupSet[backup] = true
	}

	if backupArg == "" {
		latest, err := rewriter.LatestBackup()
		if err != nil {
			return "", &backupResolveError{code: "no_backups_found", message: err.Error()}
		}
		return latest, nil
	}

	name := strings.TrimSpace(backupArg)
	name = strings.TrimPrefix(name, backupRefPrefix)
	if idx := strings.Index(name, "/"); idx > 0 {
		name = name[:idx]
	}
	prefix := backupRefPrefix + name
	if !backupSet[prefix] {
		return "", &backupResolveError{code: "backup_not_found", message: fmt.Sprintf("backup %q not found", backupArg)}
	}
	return prefix, nil
}

func writeJSON(w io.Writer, value any, compact bool) {
	encoder := json.NewEncoder(w)
	if !compact {
		encoder.SetIndent("", "  ")
	}
	_ = encoder.Encode(value)
}

func errorObject(code string, message string) Error {
	return Error{Code: code, Message: message}
}

func isFullHash(value string) bool {
	return len(value) == 40 && isHex(value)
}

func isHashPrefix(value string) bool {
	return len(value) >= minHashPrefixLength && len(value) <= 40 && isHex(value)
}

func isHex(value string) bool {
	for _, r := range value {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') {
			continue
		}
		return false
	}
	return true
}

func containsString(values []string, target string) bool {
	return slices.Contains(values, target)
}
