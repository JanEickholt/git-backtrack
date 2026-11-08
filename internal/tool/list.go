package tool

import (
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/Jan/git-backtrack/internal/gitops"
)

const defaultListLimit = 5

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
	if filter.Author != "" {
		if err := repo.CheckAuthorPattern(filter.Author); err != nil {
			writeJSON(stdout, failureResponse{Errors: []Error{errorObject("invalid_author_filter", fmt.Sprintf("invalid author pattern %q: %v", filter.Author, err))}}, *compact)
			return 2
		}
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
	date, dateRange, since, until = strings.TrimSpace(date), strings.TrimSpace(dateRange), strings.TrimSpace(since), strings.TrimSpace(until)
	filter := gitops.LogFilter{Author: strings.TrimSpace(author), Email: strings.TrimSpace(email)}
	if _, err := filter.EmailPattern(); err != nil {
		return filter, &listFilterError{code: "invalid_email_filter", message: err.Error()}
	}
	switch {
	case date != "" && dateRange != "":
		return filter, &listFilterError{code: "invalid_date_filter", message: "--date and --date-range cannot be combined"}
	case date != "" && (since != "" || until != ""):
		return filter, &listFilterError{code: "invalid_date_filter", message: "--date cannot be combined with --since/--after/--until/--before"}
	case dateRange != "" && (since != "" || until != ""):
		return filter, &listFilterError{code: "invalid_date_filter", message: "--date-range cannot be combined with --since/--after/--until/--before"}
	}

	switch {
	case date != "":
		if !isDay(date) {
			return filter, &listFilterError{code: "invalid_date", message: fmt.Sprintf("date %q must use YYYY-MM-DD", date)}
		}
		filter.FromDay, filter.ToDay = date, date
	case dateRange != "":
		from, to, ok := strings.Cut(dateRange, "..")
		from, to = strings.TrimSpace(from), strings.TrimSpace(to)
		if !ok || !isDay(from) || !isDay(to) {
			return filter, &listFilterError{code: "invalid_date_range", message: fmt.Sprintf("date range %q must use YYYY-MM-DD..YYYY-MM-DD", dateRange)}
		}
		if from > to {
			return filter, &listFilterError{code: "invalid_date_range", message: fmt.Sprintf("date range %q ends before it starts", dateRange)}
		}
		filter.FromDay, filter.ToDay = from, to
	default:
		var err error
		if filter.FromDay, filter.After, err = dateBound(since); err != nil {
			return filter, &listFilterError{code: "invalid_date_filter", message: "--since: " + err.Error()}
		}
		if filter.ToDay, filter.Before, err = dateBound(until); err != nil {
			return filter, &listFilterError{code: "invalid_date_filter", message: "--until: " + err.Error()}
		}
		if filter.FromDay != "" && filter.ToDay != "" && filter.FromDay > filter.ToDay || !filter.After.IsZero() && !filter.Before.IsZero() && filter.After.After(filter.Before) {
			return filter, &listFilterError{code: "invalid_date_filter", message: "--since is after --until"}
		}
	}
	return filter, nil
}

func isDay(value string) bool {
	_, err := time.Parse("2006-01-02", value)
	return err == nil
}

// dateBound reads a --since or --until value: a calendar day, compared with
// each commit's own local day, or an RFC3339 instant.
func dateBound(value string) (day string, instant time.Time, err error) {
	switch {
	case value == "":
		return "", time.Time{}, nil
	case isDay(value):
		return value, time.Time{}, nil
	}
	if instant, err = time.Parse(time.RFC3339, value); err != nil {
		return "", time.Time{}, fmt.Errorf("%q must be YYYY-MM-DD or an RFC3339 date and time", value)
	}
	return "", instant, nil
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
