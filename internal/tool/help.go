package tool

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
			{Name: "list", Usage: "git-backtrack list --path . --json [--ref main] [--limit N] [--offset N] [--date YYYY-MM-DD] [--date-range YYYY-MM-DD..YYYY-MM-DD] [--author PATTERN] [--email PATTERN] [--stats] [--fields hash,author_date,...] [--all]", Description: "List commits reachable from a ref, newest first in topological order, and return current head metadata. --ref takes what git takes: a branch, tag (annotated tags are peeled), remote branch, hash or revision such as HEAD~2; a local branch wins over a tag of the same name. Only commits reachable from the ref you name are returned; backup refs appear only when explicitly named via --ref. Defaults to the 5 newest commits; a bare number is shorthand for --limit. Pass --offset to skip newer ones, date/author filters to narrow results (date filters read the author date: --date, --date-range and day values of --since/--until compare each commit's calendar day in its own time zone, and --since/--until also take RFC3339 instants; --author is a git regular expression matched against \"Name <email>\", --email a case-insensitive regular expression matched against the email alone; given together a commit must match both), --stats for additions/deletions, --fields to project only the keys you need (smaller responses), or --all / --limit 0 for every reachable commit.", Flags: []string{"--path <repo>", "--ref <revision>", "--limit <n>", "--offset <n>", "--date <yyyy-mm-dd>", "--date-range <yyyy-mm-dd..yyyy-mm-dd>", "--since <date>", "--after <date>", "--until <date>", "--before <date>", "--author <pattern>", "--email <pattern>", "--mail <pattern>", "--stats", "--fields <name,name>", "--all", "--json", "--compact"}},
			{Name: "validate", Usage: "git-backtrack validate --path . --plan plan.json --json", Description: "Validate a rewrite plan and return normalized resolved operations. The whole rewrite is replayed in memory (no commit is written, no ref moves), so replay conflicts and structural problems are reported here; this may leave unreferenced tree objects that git gc prunes.", Flags: []string{"--path <repo>", "--plan <file>", "--json", "--compact"}},
			{Name: "apply", Usage: "git-backtrack apply --path . --plan plan.json --json --yes [--allow-unsigned]", Description: "Validate then apply a rewrite plan to the plan's local branch (it does not have to be checked out; if it is, the index and working tree follow). Requires --yes and creates a backup for real rewrites. Other local branches whose tip is a rewritten commit move along. Rewritten commits are signed per git config (commit.gpgsign, user.signingkey, gpg.format) or per-email keys from `git-backtrack auth set`; if a required signature cannot be made, apply fails with signing_failed and no ref moves. --allow-unsigned instead leaves commits whose author has no key unsigned and reports them as unsigned_commit warnings.", Flags: []string{"--path <repo>", "--plan <file>", "--json", "--compact", "--yes", "--allow-unsigned"}},
			{Name: "backups", Usage: "git-backtrack backups --path . --json", Description: "List all backups, oldest first. kind is rewrite for backups taken by apply and restore for the undo backups taken by restore.", Flags: []string{"--path <repo>", "--json", "--compact"}},
			{Name: "restore", Usage: "git-backtrack restore --path . --json --yes [--backup <name-or-ref>] [--force] [--ref <branch>]", Description: "Set the branches a backup holds back to their backed-up commits, in one atomic transaction. Requires --yes. Defaults to the latest rewrite backup when --backup is omitted. When a backup records rewritten tips, restore skips branches that moved or were deleted since the rewrite unless --force is given. Older backups can recreate deleted branches without --force. Only resets of existing branches produce an undo_backup_ref. Each branch_recreated_without_undo warning names a recreated branch that undo will leave in place. Fails with nothing_restored when no branch of the backup could be restored.", Flags: []string{"--path <repo>", "--json", "--compact", "--yes", "--backup <name-or-ref>", "--force", "--ref <branch>"}},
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
		OperationSchemas: operationSchemas,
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
			"list":     "{ok, ref, head, branch, total, limit, offset, remaining, truncated, commits[]}; with --fields each commit object contains only the requested keys",
			"validate": "{ok, ref, head, summary{commits_affected, commits_rewritten, dates_changed, before{min,max}, after{min,max}}, resolved_operations[], warnings[], errors[]}",
			"apply":    "{ok, ref, head (pre-rewrite tip), new_head (tip after rewrite), summary, backup_ref, changed_refs{old_hash: new_hash, a dropped commit maps to the commit now in its place and a dropped root to \"\"}, updated_refs[], warnings[], errors[]}",
			"backups":  "{ok, backups[{name, ref, kind, created_at}]}",
			"restore":  "{ok, backup_ref, undo_backup_ref?, restored_refs[], warnings[], errors[]}",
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
			"invalid_author_filter",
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
			"invalid_message",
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
			"unexpected_field",
			"unknown_operation",
			"unsupported_encoding",
			"unsupported_plan_version",
		},
		WarningCodes: []string{
			"branch_not_moved",
			"branch_not_restored",
			"branch_recreated_without_undo",
			"committer_matches_author",
			"date_after_child",
			"date_before_parent",
			"empty_edit",
			"merge_dropped",
			"merge_emptied",
			"signature_removed",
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
			"apply rewrites the plan's local branch; a ref of HEAD while HEAD is detached, a non-branch ref, a branch checked out in another worktree, a merge, cherry-pick, revert, rebase or bisect in progress on the branch in any worktree (operation_in_progress), and changes to the boundary commits of a shallow clone, whose parents are missing (shallow_boundary), are refused.",
			"apply moves every ref in one atomic transaction (recorded in the reflog) that also records a backup: refs/backtrack-backup/<name>/<branch> holds each moved branch's old commit and refs/backtrack-rewritten/<name>/<branch> its new one. Either all branches move and the backup exists, or nothing changes.",
			"restore saves the previous tips of existing branches it resets. Restoring that backup leaves recreated branches in place.",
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

// operationSchemas lists the fields each plan operation takes; validation
// refuses any other field (unexpected_field).
var operationSchemas = []OperationSchema{
	{Op: "edit", Required: []string{"op", "hash"}, Optional: []string{"author_name", "author_email", "author_date", "committer_date", "message"}, Description: "Edit metadata/message for one commit. author_name and author_email must be supplied together; they must be non-empty and free of <, >, line breaks and NUL bytes (invalid_author_identity), and surrounding whitespace is dropped. The committer name and email follow the new author only when the original commit was committed by its author; a commit someone else committed keeps its committer. Dates must be RFC3339 and not before 1970-01-01 (invalid_author_date, invalid_committer_date). When author_date changes without committer_date, the committer date is set to author date plus a deterministic 60-150s offset derived from the original hash; an explicit committer_date overrides that."},
	{Op: "drop", Required: []string{"op", "hash"}, Description: "Drop one commit; every descendant is replayed without its change, including across merges. Dropping the root makes its child the new root. Dropping a merge commit removes everything it merged in (merge_dropped warning); a merge whose merged-in commits are all dropped or folded away disappears (merge_emptied warning); a merge that still brings in a commit stays a merge, including a --no-ff merge that could have fast-forwarded."},
	{Op: "fold", Required: []string{"op", "hashes"}, Optional: []string{"anchor", "message"}, Description: "Fold multiple commits into one at the position of the oldest member. hashes must contain at least two non-merge commits on one line of history (each an ancestor of the next, merges in between are fine). anchor (default: the first hash listed) must be one of hashes and provides the author, dates and message; a non-empty message replaces the message, e.g. to combine the members' messages."},
	{Op: "smart_adjust", Required: []string{"op", "hashes", "adjustment"}, Description: "Adjust selected commit author dates with the same weighted distribution as the TUI smart adjust field. adjustment accepts +10h, -30m, 1d, or compound values like 1h +30m."},
	{Op: "distribute", Required: []string{"op", "hashes", "days", "total_hours"}, Optional: []string{"per_day_hours", "start_date"}, Description: "Spread selected commits across business days: total_hours of effort is allocated by commit weight and filled sequentially into per-day working windows (default 8h/day, 09:00 start), skipping weekends; effort crossing a window boundary carries into the next working window, so realized effort sums to total_hours. start_date (YYYY-MM-DD) defaults to the oldest selected commit's date. Fails with schedule_capacity_exceeded when total_hours exceeds days x per_day_hours."},
}
