package tool

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/Jan/git-backtrack/internal/gitops"
)

// resolveOperations turns plan operations into engine changes against the
// commits reachable from the plan's ref. It returns the changes, the
// operations with every hash resolved to its full form, and the warnings and
// errors met on the way; a plan with errors must not be applied.
func resolveOperations(operations []PlanOperation, resolver hashResolver, commits []gitops.CommitInfo, loadStats func([]string) error) ([]gitops.ForgeChange, []PlanOperation, []Warning, []Error) {
	p := &planResolver{hashes: resolver, commits: commits, loadStats: loadStats, claimed: make(map[string]string)}
	for _, op := range operations {
		if field := unexpectedField(op); field != "" {
			p.fail(Error{Code: "unexpected_field", Message: fmt.Sprintf("%s does not take %q", op.Op, field), Hash: op.Hash})
			continue
		}
		switch strings.ToLower(op.Op) {
		case "edit":
			p.edit(op)
		case "drop":
			p.drop(op)
		case "fold":
			p.fold(op)
		case "smart_adjust":
			p.smartAdjust(op)
		case "distribute":
			p.distribute(op)
		default:
			p.fail(Error{Code: "unknown_operation", Message: fmt.Sprintf("unknown operation %q", op.Op)})
		}
	}
	return p.changes, p.resolved, p.warnings, p.errors
}

// unexpectedField returns the first field op sets that its operation does not
// take, going by operationSchemas, or "" when there is none.
func unexpectedField(op PlanOperation) string {
	index := slices.IndexFunc(operationSchemas, func(schema OperationSchema) bool { return schema.Op == strings.ToLower(op.Op) })
	if index < 0 {
		return ""
	}
	schema := operationSchemas[index]
	for _, field := range []struct {
		name string
		set  bool
	}{
		{"hash", op.Hash != ""}, {"hashes", op.Hashes != nil}, {"anchor", op.Anchor != ""},
		{"author_name", op.AuthorName != nil}, {"author_email", op.AuthorEmail != nil}, {"author_date", op.AuthorDate != nil},
		{"committer_date", op.CommitterDate != nil}, {"message", op.Message != nil}, {"adjustment", op.Adjustment != nil},
		{"days", op.Days != nil}, {"per_day_hours", op.PerDayHours != nil}, {"total_hours", op.TotalHours != nil}, {"start_date", op.StartDate != nil},
	} {
		if field.set && !slices.Contains(schema.Required, field.name) && !slices.Contains(schema.Optional, field.name) {
			return field.name
		}
	}
	return ""
}

// planResolver collects what resolveOperations returns, one operation at a
// time.
type planResolver struct {
	hashes    hashResolver
	commits   []gitops.CommitInfo
	loadStats func([]string) error
	claimed   map[string]string // full hash -> the operation that changes it

	changes  []gitops.ForgeChange
	resolved []PlanOperation
	warnings []Warning
	errors   []Error
}

func (p *planResolver) fail(err Error) {
	p.errors = append(p.errors, err)
}

// resolve returns the full hash value names, or "" after reporting why it
// names no reachable commit.
func (p *planResolver) resolve(value string) string {
	hash, errs := p.hashes.resolve(value)
	p.errors = append(p.errors, errs...)
	return hash
}

// resolveAll resolves every value; ok is false unless all of them resolved.
func (p *planResolver) resolveAll(values []string) (hashes []string, ok bool) {
	hashes = make([]string, 0, len(values))
	for _, value := range values {
		if hash := p.resolve(value); hash != "" {
			hashes = append(hashes, hash)
		}
	}
	return hashes, len(hashes) == len(values)
}

// claim registers hashes for op, reporting each one an earlier operation
// already changes; it returns whether all of them were still free.
func (p *planResolver) claim(op string, hashes ...string) bool {
	free := true
	for _, hash := range hashes {
		if previous := p.claimed[hash]; previous != "" {
			p.fail(Error{Code: "duplicate_operation", Message: fmt.Sprintf("commit already has %s operation", previous), Hash: hash})
			free = false
			continue
		}
		p.claimed[hash] = op
	}
	return free
}

func (p *planResolver) edit(op PlanOperation) {
	hash := p.resolve(op.Hash)
	if hash == "" || !p.claim("edit", hash) {
		return
	}
	change, warning, err := editChange(hash, op)
	if err != nil {
		p.fail(*err)
		return
	}
	if change.HasChanges() {
		if empty := p.dropUnchangedFields(&change); empty != nil {
			warning = empty
		}
	}
	if warning != nil {
		p.warnings = append(p.warnings, *warning)
	}
	if change.HasChanges() {
		p.changes = append(p.changes, change)
	}
	p.resolved = append(p.resolved, resolvedEditOperation(hash, op))
}

// dropUnchangedFields removes the fields of an edit that equal the commit's
// current values, so they neither count as changes nor reset its committer
// date, and warns with empty_edit when nothing is left.
func (p *planResolver) dropUnchangedFields(change *gitops.ForgeChange) *Warning {
	index := slices.IndexFunc(p.commits, func(commit gitops.CommitInfo) bool { return commit.Hash == change.OriginalHash })
	if index < 0 {
		return nil
	}
	original := p.commits[index]
	if change.NewAuthor != nil && change.NewAuthor.Name == original.AuthorName && change.NewAuthor.Email == original.AuthorEmail {
		change.NewAuthor = nil
	}
	if change.NewDate != nil && change.NewDate.Equal(original.AuthorDate) && change.NewDate.Format("-0700") == original.AuthorDate.Format("-0700") {
		change.NewDate = nil
	}
	if change.NewMessage != "" && strings.TrimRight(change.NewMessage, "\n") == original.Message {
		change.NewMessage = ""
	}
	if change.HasChanges() {
		return nil
	}
	return &Warning{Code: "empty_edit", Message: "edit operation does not change anything: every field it sets already has that value", Hash: strings.ToLower(change.OriginalHash.String())}
}

func (p *planResolver) drop(op PlanOperation) {
	hash := p.resolve(op.Hash)
	if hash == "" || !p.claim("drop", hash) {
		return
	}
	p.changes = append(p.changes, gitops.ForgeChange{OriginalHash: plumbing.NewHash(hash), Operation: gitops.ForgeDrop})
	p.resolved = append(p.resolved, PlanOperation{Op: "drop", Hash: hash})
}

func (p *planResolver) fold(op PlanOperation) {
	if len(op.Hashes) < 2 {
		p.fail(errorObject("fold_requires_multiple_commits", "fold requires at least two hashes"))
		return
	}
	hashes, ok := p.resolveAll(op.Hashes)
	anchor := op.Anchor
	if anchor == "" && len(hashes) > 0 {
		anchor = hashes[0]
	}
	anchor = p.resolve(anchor)
	if !ok || anchor == "" {
		return
	}
	if !containsString(hashes, anchor) {
		p.fail(Error{Code: "fold_anchor_not_in_group", Message: "fold anchor must be part of hashes", Hash: anchor})
		return
	}
	if !p.claim("fold", hashes...) {
		return
	}
	group := make([]plumbing.Hash, len(hashes))
	for i, hash := range hashes {
		group[i] = plumbing.NewHash(hash)
	}
	anchorHash := plumbing.NewHash(anchor)
	for _, member := range group {
		change := gitops.ForgeChange{OriginalHash: member, Operation: gitops.ForgeCombine, CombineGroup: group, CombineAnchor: anchorHash}
		// The fold takes its metadata from the anchor's change.
		if member == anchorHash && op.Message != nil {
			change.NewMessage = *op.Message
		}
		p.changes = append(p.changes, change)
	}
	p.resolved = append(p.resolved, PlanOperation{Op: "fold", Hashes: hashes, Anchor: anchor, Message: op.Message})
}

func (p *planResolver) smartAdjust(op PlanOperation) {
	if len(op.Hashes) < 2 {
		p.fail(errorObject("smart_adjust_requires_multiple_commits", "smart_adjust requires at least two hashes"))
		return
	}
	if op.Adjustment == nil || strings.TrimSpace(*op.Adjustment) == "" {
		p.fail(errorObject("invalid_adjustment", "smart_adjust adjustment is required"))
		return
	}
	adjustment, ok := gitops.ParseAdjustment(*op.Adjustment)
	if !ok {
		p.fail(errorObject("invalid_adjustment", "adjustment must be a signed duration like +10h, -30m, or 1d"))
		return
	}
	hashes, ok := p.resolveAll(op.Hashes)
	if !ok || !p.claim("smart_adjust", hashes...) {
		return
	}
	if err := p.loadStats(hashes); err != nil {
		p.fail(errorObject("list_commits_failed", err.Error()))
		return
	}
	p.changes = append(p.changes, smartAdjustChanges(p.commits, hashes, adjustment)...)
	p.resolved = append(p.resolved, PlanOperation{Op: "smart_adjust", Hashes: hashes, Adjustment: op.Adjustment})
}

func (p *planResolver) distribute(op PlanOperation) {
	switch {
	case len(op.Hashes) == 0:
		p.fail(errorObject("missing_hash", "distribute requires at least one hash"))
		return
	case op.TotalHours == nil || *op.TotalHours <= 0:
		p.fail(errorObject("invalid_total_hours", "distribute requires positive total_hours"))
		return
	case op.Days == nil || *op.Days < 1:
		p.fail(errorObject("invalid_days", "distribute requires days >= 1"))
		return
	case op.PerDayHours != nil && (*op.PerDayHours <= 0 || *op.PerDayHours > gitops.MaxDistributePerDayHours):
		p.fail(errorObject("invalid_per_day_hours", fmt.Sprintf("per_day_hours must be between 0 and %v", gitops.MaxDistributePerDayHours)))
		return
	case hasIntraListDuplicate(op.Hashes):
		p.fail(errorObject("duplicate_operation", "distribute hashes must be unique within the operation"))
		return
	}
	var startDate *time.Time
	if op.StartDate != nil && strings.TrimSpace(*op.StartDate) != "" {
		parsed, err := time.Parse("2006-01-02", strings.TrimSpace(*op.StartDate))
		if err != nil {
			p.fail(errorObject("invalid_start_date", "start_date must use YYYY-MM-DD"))
			return
		}
		startDate = &parsed
	}
	hashes, ok := p.resolveAll(op.Hashes)
	if !ok || !p.claim("distribute", hashes...) {
		return
	}
	if err := p.loadStats(hashes); err != nil {
		p.fail(errorObject("list_commits_failed", err.Error()))
		return
	}
	schedule := gitops.DistributeSchedule{Days: *op.Days, PerDayHours: floatValueOr(op.PerDayHours), TotalHours: *op.TotalHours, StartDate: startDate}
	dates, err := gitops.DistributeCommitDates(p.commits, hashes, schedule)
	if errors.Is(err, gitops.ErrScheduleCapacityExceeded) {
		p.fail(errorObject("schedule_capacity_exceeded", err.Error()))
		return
	}
	if err != nil {
		p.fail(errorObject("invalid_distribute_schedule", err.Error()))
		return
	}
	for _, commit := range p.commits {
		if newDate, ok := dates[strings.ToLower(commit.Hash.String())]; ok {
			p.changes = append(p.changes, gitops.ForgeChange{OriginalHash: commit.Hash, NewDate: &newDate})
		}
	}
	p.resolved = append(p.resolved, resolvedDistributeOperation(hashes, op))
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
