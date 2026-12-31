# git-backtrack

`git-backtrack` is a history editor for local Git branches, with an interactive TUI and a JSON command interface for scripts and agents. It edits commit metadata (author, dates, message), drops commits, folds commits together, spreads or shifts commit dates, and restores backups, using a guarded workflow: the whole new history is planned and checked first, then every ref moves in one atomic transaction that also records a backup. Drops and folds work anywhere in the history: before, beside and across merge commits, and on the root commit.

Requirements and supported repositories:

- git 2.45 or newer for drops and folds (they replay history with `git merge-tree` on trees); edits alone work with older versions.
- Normal repositories, linked worktrees, sparse checkouts, bare repositories and shallow clones (everything above the shallow boundary; the boundary commits themselves lack their parents and are refused). Repositories using the reftable ref format or SHA-256 object names cannot be opened (the go-git library does not read them); the error says so.

## Install

Build from source into your personal bin directory (`~/.local/bin` by default — make sure it is on your `PATH`):

```sh
make install
```

Override the destination with `PREFIX=/usr/local make install`. To run without installing, build and use the repo-root binary:

```sh
go build -o git-backtrack ./cmd/git-backtrack
./git-backtrack
```

## TUI

Start the TUI in the current repository, or open another one:

```sh
git-backtrack
git-backtrack --path /path/to/repo
```

The default view is clean and compact. Optional display flags:

```sh
git-backtrack --graph
git-backtrack --graph --graph-order author-date   # topo, date, author-date or first-parent
git-backtrack --plain
git-backtrack --timezone
git-backtrack --email
git-backtrack --line-diffs
git-backtrack --allow-unsigned   # see "How rewritten commits are signed"
```

Changes are queued first and nothing is written until you apply them. Keys in the commit list:

| Key | Action |
| --- | --- |
| `e` | Edit the commit under the cursor: author name and email, author date and time, committer date (empty = automatic), message. Dates are shown and typed in the commit's own time zone, which the edit keeps |
| `d` | Drop the selected commits (again to keep them) |
| `f` | Fold the selected commits into one, with the author, date and message of the selected commit under the cursor (the anchor); `e` on the anchor then edits the folded commit, `e` on another member dissolves the fold |
| `space` | Select commits for `d`, `f`, `b` and `X` |
| `b` | Batch edit the selected commits: author, a time shift, message, a weighted time spread, or a smart adjust |
| `T` | Fix a time anomaly (shown when the commit is dated before its parent or after its child) |
| `X` | Shorten the messages of the selected commits to their first line |
| `c` | Clear the queued change of the commit under the cursor |
| `u`, `ctrl+z` | Undo the last change to the queue |
| `p` | Jump to the parent commit |
| `B` / `s` / `r` | Switch branch / settings (display options, per-email auth keys) / refresh |
| `R` | Restore a backup |
| `a` | Review and apply the queued changes |
| `q` | Quit |

The edit and batch screens refuse input they cannot apply as typed (an unparsable date or duration, an identity with `<`, `>` or line breaks, an empty email) and say why, instead of silently dropping it. Applying (`a`) opens a confirm screen with the planned rewrite: how many commits get new hashes, replay conflicts, refused folds, dropped merges, and tags or branches left behind. `enter` applies it.

The result screen lists the stored accounts with a GitHub or GitLab token: `↑`/`↓` picks one, `enter` pushes the rewritten branch with a lease (it only replaces the remote branch while that still points where this repository last saw it), `F` force-pushes without that check, and `R` restores a backup.

Restoring (`R`) lists the backups, then shows every branch the chosen backup would move or keep, and only acts on a second `enter`.

## Per-email auth and signing

Store GitHub/GitLab tokens and a signing key per author email in Git config:

```sh
git-backtrack auth set --email alice@example.com --github-token ghp_xxx --gitlab-token glpat_xxx --gpg-private-key ~/.gnupg/alice.asc
git-backtrack auth set --email me@uni.example --gpg-key 7C9E9A32A8D5C439           # key already in your gpg keyring
git-backtrack auth set --email work@example.com --gitlab-token glpat_xxx --gitlab-host git.example.com --local
git-backtrack auth set --email bot@example.com --ssh-private-key ~/.ssh/bot_signing # sign with an SSH key
git-backtrack auth list
git-backtrack auth get --email alice@example.com --show-tokens   # prints secrets in plaintext
git-backtrack auth remove --email alice@example.com             # delete the whole entry (add --local for repo scope)
```

Global Git config is used by default; add `--local` to store an entry only in the current repository. The TUI settings screen has an Auth keys submenu for the same entries; saving it leaves keys it cannot display (a keyring key id, a key imported with `auth set`) untouched.

What is stored, and how:

- Tokens are stored in plaintext in Git config, and `~/.gitconfig` is usually readable by every user of the machine; on shared machines, store them with `--local` in a repository only you can read, or not at all. A GitHub token is only ever sent to github.com, a GitLab token only to its `--gitlab-host` (default gitlab.com), always over HTTPS. Pushes hand the token to git through the push command's environment, not a file, and bypass credential helpers so none of them stores it.
- `--gpg-private-key` and `--ssh-private-key` copy the key into Git config base64-encoded, not encrypted: anyone who can read this machine's Git config can recover it. `auth set` warns about this on every store. Prefer `--gpg-key KEYID`, which only stores the id of a key in your gpg keyring.
- `--show-tokens` prints full tokens; avoid it in shared terminals, logs and agent transcripts. Other output masks tokens to their last 4 characters.

### How rewritten commits are signed

Every commit a rewrite creates (edited, replayed, folded, or recreated descendant) is re-signed. Git config is read through `git config`, so all scopes, includes and `GIT_CONFIG_*` overrides apply and a local `commit.gpgsign=false` beats a global `true`. For each commit the key is chosen in this order:

1. A per-email key from `auth set` for the commit's author email, GPG before SSH (used even when `commit.gpgsign` is off).
2. If `commit.gpgsign=true`: the default `user.signingkey` (honoring `gpg.format` — `openpgp`, `x509` via gpgsm, or `ssh` — and `gpg.program`), but only when the author email is `user.email`, a UID of that GPG key, or the commit keeps its author and was already signed by that key. The default key is never attached to someone else's commits.
3. Otherwise the commit stays unsigned.

If signing is required and no key fits, or gpg/ssh-keygen fails, the rewrite aborts with `signing_failed` before any ref moves. `apply --allow-unsigned` (in the TUI: `--allow-unsigned` or the "Unsigned commits" setting) instead leaves the commits whose author has no key unsigned and lists them (`unsigned_commit` warnings in JSON mode, the result screen in the TUI). Verify after a rewrite with `git log --format='%h %G? %s' <base>..HEAD` (expect `G`).

## JSON tool mode

Agents and scripts can use the JSON command interface instead of driving the TUI. `help --json` prints the full machine-readable contract: commands, plan schema, operations, error and warning codes, exit codes and safety notes.

```sh
git-backtrack help --json
git-backtrack list --path . --json
git-backtrack validate --path . --plan plan.json --json
git-backtrack apply --path . --plan plan.json --json --yes
git-backtrack backups --path . --json
git-backtrack restore --path . --json --yes
```

Every response is one JSON object with `ok`, and `errors`/`warnings` arrays of `{code, message, hash?}` objects. Exit status 0 means success, 1 that the request was understood but refused or failed (plan errors, replay conflicts, missing `--yes`, repository or git failures), and 2 an invalid invocation (unknown command or flag, malformed flag value, missing or unreadable plan file, malformed plan JSON, invalid filter); invocation errors are JSON too (`unknown_command`, `invalid_flag`). A failed `list` or `backups` prints only `ok`, `errors` and, once resolved, `ref` and `head`. Add `--compact` to any command for single-line JSON.

### list

`list` returns the 5 newest commits by default, newest first in topological order (children before parents, even when dates are out of order). The response includes `total` (reachable count after filters), `limit` (omitted when uncapped), `offset` (omitted when 0), `remaining` (commits beyond the returned window, omitted when 0) and `truncated`.

```sh
git-backtrack list --path . --json --limit 20          # or just: list 20
git-backtrack list --path . --json --offset 5          # next page after the default 5
git-backtrack list --path . --json --date 2026-07-12
git-backtrack list --path . --json --date-range 2026-07-01..2026-07-12
git-backtrack list --path . --json --since 2026-07-01 --until 2026-07-12
git-backtrack list --path . --json --author "Alice" --email "@example\.com$"
git-backtrack list --path . --json --stats             # include additions/deletions per commit
git-backtrack list --path . --json --fields hash,author_date,subject
git-backtrack list --path . --json --all               # or --limit 0
git-backtrack list --path . --json --ref v1.2          # a tag, remote branch, hash or HEAD~3 works too
```

Date filters read the author date, the one every response shows and plans edit. `--date`, `--date-range` and day values of `--since`/`--until` (inclusive) compare the commit's calendar day in its own time zone; `--since`/`--until` also take RFC3339 instants. A reversed range is refused (`invalid_date_range`, `invalid_date_filter`), and so is an `--author` pattern git cannot compile (`invalid_author_filter`), with exit status 2.

`--ref` (default `HEAD`) takes what git takes; annotated tags are peeled to their commit, and a local branch wins over a tag of the same name. `ref` in the response is the full ref name, or the commit hash for a revision such as `HEAD~3`.

`--author` is a git regular expression matched against the author's `Name <email>`; `--email` (alias `--mail`) is a case-insensitive regular expression matched against the author email alone. Given together, a commit must match both. `--fields` projects each commit onto the named keys (`hash`, `short_hash`, `parents`, `author_name`, `author_email`, `author_date`, `subject`, `message`, `additions`, `deletions`).

### Plans

A plan names a local branch (`ref`) and its current tip (`expected_head`), so stale plans are rejected, plus a list of operations (an empty list is a valid no-op plan). The branch does not have to be checked out; if it is, the index and working tree follow the rewrite.

```json
{
  "version": 1,
  "ref": "main",
  "expected_head": "0123456789abcdef0123456789abcdef01234567",
  "operations": [
    {"op": "edit", "hash": "89abcde", "message": "Improve release notes", "author_date": "2026-07-01T10:00:00+02:00"},
    {"op": "drop", "hash": "fedcba9"},
    {"op": "fold", "hashes": ["1111111", "2222222"], "anchor": "1111111"},
    {"op": "smart_adjust", "hashes": ["3333333", "4444444", "5555555"], "adjustment": "+10h"},
    {"op": "distribute", "hashes": ["6666666", "7777777"], "days": 5, "total_hours": 30, "per_day_hours": 6, "start_date": "2026-07-06"}
  ]
}
```

Hashes may be full 40-character hashes or unambiguous hex prefixes of at least 7 characters, and must be reachable from `ref`. Each commit may appear in only one operation, and an operation may only carry the fields its schema in `help --json` (`operation_schemas`) lists; any other field is refused with `unexpected_field`.

- `edit` changes any of `author_name` + `author_email` (always together), `author_date`, `committer_date` (RFC3339) and `message`. Identities must be non-empty and free of `<`, `>`, line breaks and NUL bytes (`invalid_author_identity`); surrounding whitespace is dropped. The committer name and email follow the new author only when the commit was committed by its author; a commit someone else committed (a maintainer, a forge's web UI) keeps its committer. A replacement message is stored as given, with a trailing newline added; a blank message or one with a NUL byte is refused (`invalid_message`). Changing the identity or message of a commit stored in a legacy encoding (an `encoding` header such as ISO-8859-1) converts all of its text to UTF-8, as `git rebase` does; an encoding git-backtrack cannot convert is refused (`unsupported_encoding`).
- `drop` removes a commit and replays every descendant without its change, merges included: a merge keeps its shape and its original conflict resolution, and only what changed underneath each side is carried in. Dropping the root makes its child the new root. Dropping a merge commit removes everything it merged in from the branch (the merged branch itself is untouched). A merge left with nothing to merge (one parent already contains the other) disappears.
- `fold` combines its commits into one at the position of the oldest member, with the anchor's author, dates and message; `anchor` defaults to the first hash listed, and a non-empty `message` replaces the message (to combine the members' messages, say). Members must be non-merge commits on one line of history (each an ancestor of the next), with any number of merges in between.
- `smart_adjust` shifts author dates like the TUI smart adjust. Provide at least two commits in newest-first order and an `adjustment` such as `+10h`, `-30m`, `1d`, or `1h +30m`. The newest selected commit receives the full adjustment, the oldest stays fixed, and commits in between are weighted by size and subject type.
- `distribute` spreads the selected commits over business days: `total_hours` of effort is split by commit weight and filled into working windows of `per_day_hours` (default 8) over `days` days from `start_date` (default: the oldest selected commit's day), skipping weekends. Windows start at 09:00, or early enough to end by midnight when `per_day_hours` exceeds 15, and dates are placed in the time zone (UTC offset) of the oldest selected commit. It fails with `schedule_capacity_exceeded` when `total_hours` exceeds `days × per_day_hours`.

`validate` replays the whole plan in memory without writing commits or moving refs, so replay conflicts (`replay_conflict`, naming the commit and files), invalid folds and refused branches are reported before `apply`. It may leave unreferenced tree objects behind, which `git gc` prunes. Rewriting is refused for a plan whose `ref` is `HEAD` while HEAD is detached (`detached_head`; a plan naming a branch works then), a branch checked out in another worktree (`branch_checked_out_elsewhere`), a branch with a merge, cherry-pick, revert, rebase or bisect in progress in any worktree (`operation_in_progress`), and changes to the boundary commits of a shallow clone, whose parents are missing (`shallow_boundary`; deepen the clone with `git fetch --deepen=<n>` first). Dates before 1970 cannot be stored in a commit (`invalid_author_date`, `invalid_committer_date`).

### Warnings

`validate`, `apply` and `restore` responses may include `warnings`. They point out side effects worth reviewing.

- `date_before_parent` / `date_after_child` — a commit whose date the plan changes (an edit, or a fold carrying its anchor's date) ends up earlier than its parent's, or later than a child's, post-plan author date. Parent edges follow the rewritten history: a dropped commit gives way to its first parent.
- `committer_matches_author` — an explicit `committer_date` equals the `author_date`.
- `empty_edit` — an `edit` operation does not change anything.
- `merge_dropped` — a dropped merge commit also removes the commits it merged in.
- `merge_emptied` — every commit a merge brought in is dropped or folded away, so the merge has nothing left to merge and disappears. A merge that still brings in a commit stays a merge, including a `--no-ff` merge that could have fast-forwarded.
- `signature_removed` — a rewritten commit is signed, but signing is off (`commit.gpgsign`) and its author has no per-email key, so its rewrite will be unsigned.
- `tag_not_moved` — a tag points at a rewritten commit; tags never move, so it keeps the old history reachable.
- `branch_not_moved` — another branch's tip is rewritten but it stays on the old history (checked out in another worktree, or all its commits were dropped).
- `unsigned_commit` (apply with `--allow-unsigned`) — the rewrite of this commit was left unsigned because no key exists for its author. It names the original commit.
- `branch_not_restored` (restore) — a branch of the backup was left alone; the message says why.
- `branch_recreated_without_undo` (restore) names a deleted branch that restore recreated. Undo leaves it in place.

### Backups and restore

Every `apply` that moves a ref records a backup in the same atomic transaction: `refs/backtrack-backup/<timestamp>/<branch>` holds the old tip of each branch it moved and `refs/backtrack-rewritten/<timestamp>/<branch>` the new one (a `-NN` suffix keeps two backups in one second apart). `backups` lists them, oldest first:

```json
{
  "ok": true,
  "backups": [
    {"name": "20260701-120000", "ref": "refs/backtrack-backup/20260701-120000", "kind": "rewrite", "created_at": "2026-07-01T10:00:00Z"},
    {"name": "20260701-121500-restore", "ref": "refs/backtrack-backup/20260701-121500-restore", "kind": "restore", "created_at": "2026-07-01T10:15:00Z"}
  ]
}
```

`restore` requires `--yes` and restores branches to their saved tips in one transaction. Without `--backup` it picks the latest `rewrite` backup. You can pass a bare name, the full prefix ref or a ref with a branch suffix. Pass `--ref main` to check out a branch afterwards.

When the backup records rewritten tips, restore skips branches that moved or were deleted since the rewrite and reports `branch_not_restored`. Use `--force` to reset moved branches and recreate deleted ones. Older backups without rewritten tips can do both without `--force`. A branch with a merge, rebase or bisect in progress is skipped even with `--force`. If no branch could be restored, the command fails with `nothing_restored`.

**Undo covers only existing branches that restore resets.** Their previous tips are saved in a `restore` backup. Pass its `undo_backup_ref` to `restore --backup` to put those tips back. Recreated branches stay in place. Each has a `branch_recreated_without_undo` warning naming its full ref. If restore only recreates branches or finds them already at their saved tips, the response omits `undo_backup_ref`.

```sh
git-backtrack restore --path . --json --yes --backup 20260701-120000 --ref main
git-backtrack restore --path . --json --yes --force    # also reset branches that moved since
```

Backups keep the old history, dropped commits included, reachable until they are deleted; there is no command for that yet. To remove one, for example after dropping a commit that leaked a secret, delete its refs and let git prune the objects:

```sh
git for-each-ref --format='delete %(refname)' refs/backtrack-backup/20260701-120000/ refs/backtrack-rewritten/20260701-120000/ | git update-ref --stdin
git reflog expire --expire=now --all && git gc --prune=now
```

Commits already pushed stay on the remote, and `git push --mirror` would publish the backup refs.

Backups made by earlier versions hold every local branch and no new tips; restoring one resets every branch it holds, as before.

## Author and committer dates

When a plan changes an `author_date` without an explicit `committer_date`, the committer date is set 60–150 seconds after the author date, derived deterministically from the original commit hash, so the same plan always produces the same result and the two dates differ. It keeps the committer's original time zone. An explicit `committer_date` overrides the offset and is written as given; one equal to the author date gets a `committer_matches_author` warning. Commits whose dates the plan does not touch, replayed descendants included, keep both original dates (unlike `git rebase`, which stamps the current time as committer date).

## Safety

History rewrites are only applied after validation. `apply` requires `--yes`, checks the expected head, builds and signs the complete new history first, and only then moves the refs and writes the backup in one atomic `git update-ref` transaction recorded in the reflog. A failed apply (conflict, signing failure, conflicting local changes, a branch that moved meanwhile) leaves every ref, the index, the working tree and the backup list as they were.

- Replays write commit objects directly: git hooks never run and commit messages are kept byte for byte (no `commit.cleanup` stripping).
- Other local branches whose tip is a rewritten commit move along (like `git rebase --update-refs`); `updated_refs` lists every branch that moved. Branches checked out in another worktree stay put and are reported. Tags never move.
- The `apply` response reports `head` (the tip before the rewrite), `new_head` (the tip after it) and `changed_refs` (old commit → the commit now in its place; a dropped root maps to `""`).
- Drops, folds and restores update the index and working tree like `git checkout`; uncommitted changes that conflict with the new tree abort the operation before anything moves.

Deferred improvements and known limitations are tracked in [FOLLOWUPS.md](FOLLOWUPS.md).
