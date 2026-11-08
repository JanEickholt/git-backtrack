# Deferred follow-ups

Deliberate deferrals from the improvement pass (Aug 2026). Each entry notes
what triggers the upgrade.

## Validation & plans

| Item | Notes | Upgrade trigger |
|------|-------|-----------------|
| Warn on explicit date fusion | User-supplied `committer_date == author_date` silently recreates the uniform-equality fingerprint the auto-offset exists to kill. An informational warning fits the existing warning pattern (`empty_edit`). | First real plan hits it, or fingerprint concern becomes primary |
| Committer-axis ordering validation | Ordering warnings are author-date-only. Auto offsets are bounded (≤150s) so noise is minimal; explicit committer dates are unvalidated. | Users set explicit far-future/past committer dates |
| Old-vs-new delta reporting | Summary shows before→after spans over date-changed commits; per-commit deltas would add response bulk for rare need. | Someone asks for per-commit diff output |

## Signing

| Item | Notes | Upgrade trigger |
|------|-------|-----------------|
| TUI `--allow-unsigned` | Tool mode can opt into leaving keyless authors unsigned; the TUI only shows the `signing_failed` error. Workaround: `auth set --gpg-key` for the author or a local `commit.gpgsign=false`. | TUI-first user rewrites other authors with global signing on |

## TUI parity

| Item | Notes | Upgrade trigger |
|------|-------|-----------------|
| Manual committer date entry | Tool mode supports `committer_date`; TUI edit flow doesn't expose it yet. `cloneForgeChanges`/`forgeChangeEqual` already handle the field, so wiring is contained. | TUI-first user wants manual control |

## Rewrite engine

| Item | Notes | Upgrade trigger |
|------|-------|-----------------|
| Full history walk | Every plan lists the whole history reachable from the branch (`rev-list --parents`) even when only recent commits change. Cheap next to the commit listing validation already does. | Repositories past ~1M commits feel slow |
| One merge-tree process per replayed merge | Each replayed commit spawns `git merge-tree`; dropping a commit thousands of commits deep takes seconds. `merge-tree --stdin` could batch them in one process. | Deep replays become common |
| Merge commits in folds | Folds refuse merge members (`fold_contains_merge`); dropping a merge (un-merge) is supported instead. | Someone needs to squash a merge into a neighbor |
| Moving tags | Tags on rewritten commits only get a `tag_not_moved` warning, like `git rebase`. An opt-in flag could re-point lightweight tags and re-create annotated ones. | Users rewrite released history and want tags to follow |

## Storage & repo hygiene

| Item | Notes | Upgrade trigger |
|------|-------|-----------------|
| Encrypted secret storage | Tokens/keys sit encoded (not encrypted) in `.gitconfig`. Local threat model accepted for now; `auth set` warns on every store. OS keychain via keyring library adds a heavy dependency. | Multi-user machines or sync'd dotfiles make plaintext-adjacent storage unacceptable |
| Untrack built binary | Repo convention tracks the 14MB `git-backtrack` binary ("chore: bump binary" commits). `.gitignore` + `git rm --cached` would slim the history; breaks anyone relying on the tracked artifact. | Decide artifact distribution story |

## Test coverage notes

| Item | Notes | Upgrade trigger |
|------|-------|-----------------|
| DST-transition window tests | Distribute windows use absolute duration from local 09:00; transition-day skew is cosmetic per review trace but the invariant is untested. | Any report of odd timestamps around DST changes |
