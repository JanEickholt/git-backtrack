# git-backtrack

`git-backtrack` is an interactive history editor for local Git branches. It can edit commit metadata, drop commits, and fold commits together using a guarded replay workflow that creates backups before rewriting history. Drops and folds work anywhere in the history: before, beside and across merge commits, and on the root commit.

Requires git 2.45 or newer for drops and folds (they replay history with `git merge-tree`); edits alone work with older versions.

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

## Usage

Start the TUI in the current repository:

```sh
git-backtrack
```

Open a different repository:

```sh
git-backtrack --path /path/to/repo
```

The default view is clean and compact. Optional display flags are available when launching the TUI:

```sh
git-backtrack --graph
git-backtrack --graph --graph-order author-date
git-backtrack --plain
git-backtrack --timezone
git-backtrack --email
git-backtrack --line-diffs
```

Graph order can be `topo`, `date`, `author-date`, or `first-parent`.

Inside the TUI, press `s` to toggle display settings at runtime.

## Per-email auth and signing

Store GitHub/GitLab tokens and a GPG private signing key per author email in Git config:

```sh
git-backtrack auth set --email alice@example.com --github-token ghp_xxx --gitlab-token glpat_xxx --gpg-private-key ~/.gnupg/alice.asc
git-backtrack auth set --email work@example.com --gpg-private-key ~/work.asc --local
git-backtrack auth set --email me@uni.example --gpg-key 7C9E9A32A8D5C439   # key already in your gpg keyring
git-backtrack auth list
git-backtrack auth get --email alice@example.com --show-tokens   # prints secrets in plaintext
git-backtrack auth remove --email alice@example.com             # delete the whole entry (add --local for repo scope)
```

Global Git config is used by default (`--global` is accepted for compatibility). Add `--local` to store entries only in the current repository. The TUI Settings screen also includes an Auth keys submenu for editing GitHub token, GitLab token, and importing a GPG private key per email. The key material is stored encoded, not encrypted, in Git config — anyone who can read this machine's Git config can recover it, so treat these entries as secrets and never commit them. `auth set` prints this warning on every store; auth output shows only the derived fingerprint/status otherwise. During rewrites, a configured per-email GPG private key overrides the default `user.signingkey` when signing commits for that email.

`--gpg-key KEYID` maps an email to a key that already lives in your gpg keyring and stores only the id, so prefer it over `--gpg-private-key`. `--show-tokens` prints full tokens; avoid it in shared terminals, logs and agent transcripts.

### How rewritten commits are signed

Every commit a rewrite creates (edited, replayed, folded, or recreated descendant) is re-signed. Git config is read through `git config`, so all scopes, includes and `GIT_CONFIG_*` overrides apply and a local `commit.gpgsign=false` beats a global `true`. For each commit the key is chosen in this order:

1. A per-email key from `auth set` for the commit's author email (used even when `commit.gpgsign` is off).
2. If `commit.gpgsign=true`: the default `user.signingkey` (honoring `gpg.format` — `openpgp`, `x509` via gpgsm, or `ssh` — and `gpg.program`), but only when the author email is `user.email`, a UID of that GPG key, or the commit keeps its author and was already signed by that key. The default key is never attached to someone else's commits.
3. Otherwise the commit stays unsigned.

If signing is required and no key fits, or gpg/ssh-keygen fails, the rewrite aborts with `signing_failed` before any ref moves (the backup ref is still created). `apply --allow-unsigned` instead leaves those commits unsigned and lists them as `unsigned_commit` warnings. Verify after a rewrite with `git log --format='%h %G? %s' <base>..HEAD` (expect `G`).

After applying rewrites in the TUI, the result screen lists configured accounts with GitHub or GitLab tokens so you can push the rewritten branch directly instead of pushing manually.

## JSON Tool Mode

Agents and scripts can use the JSON command interface instead of driving the TUI:

```sh
git-backtrack help --json
git-backtrack list --path . --json
git-backtrack validate --path . --plan plan.json --json
git-backtrack apply --path . --plan plan.json --json --yes
git-backtrack backups --path . --json
git-backtrack restore --path . --json --yes --backup 20250101-120000
```

`list` returns the 5 newest commits by default to keep responses small, newest first in topological order (children before parents, even when dates are out of order). Pass `--limit N` to request a different count, `--offset N` to skip newer commits (paginate), `--date YYYY-MM-DD` or `--date-range YYYY-MM-DD..YYYY-MM-DD` to filter by author date, `--since/--after` and `--until/--before` for open-ended ranges, `--author` or `--email/--mail` to filter author identity, `--stats` to include per-commit `additions`/`deletions`, or `--limit 0` (or `--all`) for every reachable commit. The response includes `total` (reachable count after filters), `limit` (applied cap, omitted when uncapped), `offset` (skipped newest count, omitted when 0), `remaining` (commits beyond the returned window, omitted when 0), and `truncated` (true when the response was capped or offset):

```sh
git-backtrack list --path . --json --limit 20
git-backtrack list --path . --json --offset 5          # next page after the default 5
git-backtrack list --path . --json --date 2026-07-12
git-backtrack list --path . --json --date-range 2026-07-01..2026-07-12
git-backtrack list --path . --json --author "Alice"
git-backtrack list --path . --json --email "alice@example.com"
git-backtrack list --path . --json --stats             # include additions/deletions per commit
git-backtrack list --path . --json --all
```

Add `--compact` to any JSON command to emit the response on a single line with no indentation (useful when piping into `jq -c` or another agent):

```sh
git-backtrack help --json --compact
git-backtrack list --path . --json --compact
```

`backups` lists every `refs/backtrack-backup/<timestamp>` prefix in the repository:

```json
{
  "ok": true,
  "backups": [
    {"name": "20250101-120000", "ref": "refs/backtrack-backup/20250101-120000", "created_at": "2025-01-01T12:00:00Z"}
  ]
}
```

`restore` re-points branch refs from a backup. It requires `--yes`. Without `--backup`, the latest backup is chosen. `--backup` accepts a bare name (`20250101-120000`), the full prefix ref (`refs/backtrack-backup/20250101-120000`), or a ref with branch suffix (`refs/backtrack-backup/20250101-120000/main`). Pass `--ref main` to check out a branch after restoring.

```sh
git-backtrack restore --path . --json --yes --backup 20250101-120000 --ref main
```

A plan names a local branch (`ref`) and its current tip (`expected_head`), so stale rewrites are rejected. The branch does not have to be checked out; if it is, the index and working tree follow the rewrite. A detached HEAD or a branch checked out in another worktree is refused.

```json
{
  "version": 1,
  "ref": "main",
  "expected_head": "0123456789abcdef0123456789abcdef01234567",
  "operations": [
    {
      "op": "edit",
      "hash": "89abcde",
      "message": "Improve release notes"
    },
    {
      "op": "drop",
      "hash": "fedcba9"
    },
    {
      "op": "fold",
      "hashes": ["1111111", "2222222"],
      "anchor": "1111111"
    },
    {
      "op": "smart_adjust",
      "hashes": ["3333333", "4444444", "5555555"],
      "adjustment": "+10h"
    }
  ]
}
```

Hashes may be full 40-character hashes or unambiguous hex prefixes of at least 7 characters.

`drop` removes a commit and replays every descendant without its change, merges included: a merge keeps its shape and its original conflict resolution, and only what changed underneath each side is carried in. Dropping the root makes its child the new root. Dropping a merge commit removes everything it merged in from the branch (the merged branch itself is untouched); a merge whose merged-in commits are all dropped disappears. `fold` combines its commits into one at the position of the oldest member, with the anchor's author, date and message; members must be non-merge commits on one line of history (each an ancestor of the next), with any number of merges in between.

`validate` replays the whole plan in memory without writing commits or moving refs, so replay conflicts (`replay_conflict`, naming the commit and files) and invalid folds are reported before `apply`. This may leave unreferenced tree objects behind, which `git gc` prunes.

`smart_adjust` applies the TUI smart-adjust date distribution in JSON mode. Provide at least two commits in newest-first order and an `adjustment` duration such as `+10h`, `-30m`, `1d`, or `1h +30m`. The newest selected commit receives the full adjustment, the oldest stays fixed, and intermediate commits are weighted by commit size and subject type.

### Warnings

`validate` and `apply` responses may include informational `warnings` entries. Warnings never block the rewrite — they surface potential mistakes the caller should review.

- `date_before_parent` — a commit whose date the plan changes (an edit, or a fold carrying its anchor's date) ends up earlier than its parent's post-plan `author_date`.
- `date_after_child` — such a commit ends up later than a child's post-plan `author_date`.
- `committer_matches_author` — an explicit `committer_date` equals the `author_date`.
- `empty_edit` — an `edit` operation did not change any fields.
- `merge_dropped` — a dropped merge commit also removes the commits it merged in.
- `merge_emptied` — every commit a merge brought in is dropped, so the merge disappears too.
- `tag_not_moved` — a tag points at a rewritten commit; tags never move, so it keeps the old history reachable.
- `branch_not_moved` — another branch's tip is rewritten but it stays on the old history (checked out in another worktree, or all its commits were dropped).
- `unsigned_commit` (apply only, with `--allow-unsigned`): a rewritten commit was left unsigned because no key exists for its author.

Parent edges in the date checks follow the rewritten history: a dropped commit gives way to its first parent.

## Author and committer dates

Rewrites never write identical author and committer dates. When a plan changes an `author_date` without an explicit `committer_date`, the committer date is set 60–150 seconds after the author date, derived deterministically from the original commit hash — so the same plan always produces the same result, and rewritten commits don't share the uniform `author == committer` pattern that real histories rarely have. An explicit `committer_date` (RFC3339) on an `edit` operation overrides the offset. Commits whose dates the plan doesn't touch keep their original author/committer divergence untouched. This is a behavior change from earlier versions, which fused both dates to the new author date.

## Safety

History rewrites are only applied after validation. `apply` requires explicit confirmation, checks the expected head, builds and signs the complete new history first, and only then creates a backup of every local branch (`refs/backtrack-backup/<timestamp>/<branch>`, with a `-NN` suffix if two land in the same second) and moves the refs in one atomic `git update-ref` transaction recorded in the reflog. A failed apply (conflict, signing failure, conflicting local changes, a branch that moved meanwhile) leaves every ref, the index, the working tree and the backup list as they were.

- Replays write commit objects directly: git hooks never run and commit messages are kept byte for byte (no `commit.cleanup` stripping).
- Other local branches whose tip is a rewritten commit move along (like `git rebase --update-refs`); `updated_refs` lists every branch that moved. Branches checked out in another worktree stay put and are reported. Tags never move.
- The `apply` response reports `head` (the tip before the rewrite), `new_head` (the tip after it) and `changed_refs` (old commit → the commit now in its place; a dropped root maps to `""`).
- Drops, folds and restores update the index and working tree like `git checkout`; uncommitted changes that conflict with the new tree abort the operation before anything moves.
- In the TUI, the confirm screen shows the planned rewrite (replay conflicts, refused folds, dropped merges, tags and branches left behind) before anything is applied.

Deferred improvements and known limitations are tracked in [FOLLOWUPS.md](FOLLOWUPS.md).
