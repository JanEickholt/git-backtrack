# Deferred follow-ups

Deliberate deferrals from the improvement pass (Aug 2026). Each entry notes
what triggers the upgrade.

## Validation & plans

| Item | Notes | Upgrade trigger |
|------|-------|-----------------|
| Committer-axis ordering validation | Ordering warnings are author-date-only. Auto offsets are bounded (≤150s) so noise is minimal; explicit committer dates are unvalidated. | Users set explicit far-future/past committer dates |
| Old-vs-new delta reporting | Summary shows before→after spans over date-changed commits; per-commit deltas would add response bulk for rare need. | Someone asks for per-commit diff output |

## Rewrite engine

| Item | Notes | Upgrade trigger |
|------|-------|-----------------|
| Full history walk | Every plan lists the whole history reachable from the branch (`rev-list --parents`), and `validate` loads metadata including messages for every reachable commit, even when only recent commits change. Measured for an edit: a 20,001-commit rewrite of a 30k-commit history validates in 0.5s and applies in 0.9s. | Repositories past ~1M commits feel slow or use too much memory |
| One merge-tree process per overlapping replay | Replayed commits are merged in process, path by path. A commit that changes a path the rewrite also changed, or deletes or adds a path the rewrite also deleted or added (where rename detection may pair it), spawns `git merge-tree` instead, about 1 ms each. `merge-tree --stdin` could batch those in one process. | Deep replays in which most commits touch the rewritten paths become common |
| Replay writes a loose tree per commit | A drop or fold replays every descendant, writing each new tree as a loose object and reading it back, `validate` included. Measured: a drop near the root of a 20k-commit history with 50 top-level directories validates in 2.6s; with 500 top-level directories it costs about 1 ms per replayed commit (a reviewer measured 63s for 50k commits). Staging objects in a temporary object directory during `validate`, keeping written trees in memory and writing one packfile on `apply` would cut both time and disk use. | Deep drops or folds in wide repositories become common |
| Resolving replay conflicts | A drop or fold whose removed change a later commit builds on fails with `replay_conflict`, naming the commit and paths; nothing is written. There is no way to resolve the conflict inside git-backtrack, unlike `git rebase`'s stop-and-continue. A per-plan merge strategy (`-X ours`/`theirs`) would cover the mechanical cases; a stop-and-continue mode would need a checkout of the conflicted commit. | Users regularly hit conflicts they would resolve by hand |
| Merge commits in folds | Folds refuse merge members (`fold_contains_merge`); dropping a merge (un-merge) is supported instead. | Someone needs to squash a merge into a neighbor |
| Moving tags | Tags on rewritten commits only get a `tag_not_moved` warning, like `git rebase`. An opt-in flag could re-point lightweight tags and re-create annotated ones. | Users rewrite released history and want tags to follow |

## Storage & repo hygiene

| Item | Notes | Upgrade trigger |
|------|-------|-----------------|
| Encrypted secret storage | Tokens sit in plaintext and imported private keys base64-encoded (not encrypted) in git config, which is often world-readable (`~/.gitconfig` is usually 0644). Storing them also passes each value as a `git config` argument, visible in the process list for the milliseconds that command runs; git has no way to read a config value from stdin. Local single-user threat model accepted for now; `auth set` warns on every store and `--gpg-key` avoids storing key material. OS keychain via a keyring library, or `git credential approve` (reads stdin) feeding the user's credential helper, would fix both. | Multi-user machines or sync'd dotfiles make plaintext-adjacent storage unacceptable |
| Reftable and SHA-256 repositories | go-git v5 reads neither the reftable ref format nor SHA-256 object names, so such repositories are refused with an explanation. Moving the remaining go-git reads and object writes to git plumbing (`cat-file --batch`, `hash-object -w --stdin`) would lift both. | Reftable becomes git's default, or a user needs SHA-256 |
| Untrack built binary | Repo convention tracks the 14MB `git-backtrack` binary ("chore: bump binary" commits). `.gitignore` + `git rm --cached` would slim the history; breaks anyone relying on the tracked artifact. | Decide artifact distribution story |

## Test coverage notes

| Item | Notes | Upgrade trigger |
|------|-------|-----------------|
| DST-transition window tests | Distribute windows use absolute duration from local 09:00; transition-day skew is cosmetic per review trace but the invariant is untested. | Any report of odd timestamps around DST changes |
