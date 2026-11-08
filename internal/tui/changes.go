package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Jan/git-backtrack/internal/gitops"
	"github.com/go-git/go-git/v5/plumbing"
)

var foldColors = []string{"11", "13", "10", "12", "14", "9"}

type foldDisplay struct {
	ID     int
	Label  string
	Color  string
	Hashes []plumbing.Hash
}

type foldDisplayIndex struct {
	ByHash map[string]foldDisplay
	Groups []foldDisplay
}

func (m *Model) setChange(change gitops.ForgeChange) {
	if m.editMap == nil {
		m.editMap = make(map[string]*gitops.ForgeChange)
	}
	hash := change.OriginalHash.String()
	for i := range m.editQueue {
		if m.editQueue[i].OriginalHash.String() == hash {
			m.editQueue[i] = change
			m.rebuildEditMap()
			return
		}
	}
	m.editQueue = append(m.editQueue, change)
	m.rebuildEditMap()
}

func (m *Model) applyWithUndo(fn func()) {
	before := cloneForgeChanges(m.editQueue)
	fn()
	m.recordUndoIfChanged(before)
}

func (m *Model) recordUndoIfChanged(before []gitops.ForgeChange) {
	m.rebuildEditMap()
	if forgeChangesEqual(before, m.editQueue) {
		return
	}
	m.undoStack = append(m.undoStack, before)
}

func (m *Model) undoLastChange() bool {
	if len(m.undoStack) == 0 {
		return false
	}
	last := m.undoStack[len(m.undoStack)-1]
	m.undoStack = m.undoStack[:len(m.undoStack)-1]
	m.editQueue = cloneForgeChanges(last)
	m.rebuildEditMap()
	return true
}

func cloneForgeChanges(changes []gitops.ForgeChange) []gitops.ForgeChange {
	cloned := make([]gitops.ForgeChange, len(changes))
	for i, change := range changes {
		cloned[i] = change
		if change.NewAuthor != nil {
			author := *change.NewAuthor
			cloned[i].NewAuthor = &author
		}
		if change.NewDate != nil {
			date := *change.NewDate
			cloned[i].NewDate = &date
		}
		if change.NewCommitterDate != nil {
			date := *change.NewCommitterDate
			cloned[i].NewCommitterDate = &date
		}
		if change.CombineGroup != nil {
			cloned[i].CombineGroup = append([]plumbing.Hash(nil), change.CombineGroup...)
		}
	}
	return cloned
}

func forgeChangesEqual(a, b []gitops.ForgeChange) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !forgeChangeEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

func forgeChangeEqual(a, b gitops.ForgeChange) bool {
	if a.OriginalHash != b.OriginalHash || a.Operation != b.Operation || a.NewMessage != b.NewMessage || a.CombineAnchor != b.CombineAnchor {
		return false
	}
	if !slices.Equal(a.CombineGroup, b.CombineGroup) {
		return false
	}
	if (a.NewAuthor == nil) != (b.NewAuthor == nil) {
		return false
	}
	if a.NewAuthor != nil && *a.NewAuthor != *b.NewAuthor {
		return false
	}
	if (a.NewDate == nil) != (b.NewDate == nil) {
		return false
	}
	if a.NewDate != nil && !a.NewDate.Equal(*b.NewDate) {
		return false
	}
	if (a.NewCommitterDate == nil) != (b.NewCommitterDate == nil) {
		return false
	}
	if a.NewCommitterDate != nil && !a.NewCommitterDate.Equal(*b.NewCommitterDate) {
		return false
	}
	return true
}

func (m *Model) removeChange(hash string) {
	if m.editMap == nil || m.editMap[hash] == nil {
		return
	}
	newQueue := make([]gitops.ForgeChange, 0, len(m.editQueue))
	for _, change := range m.editQueue {
		if change.OriginalHash.String() != hash {
			newQueue = append(newQueue, change)
		}
	}
	m.editQueue = newQueue
	m.rebuildEditMap()
}

// dissolveFolds removes every fold that contains one of hashes, so no fold is
// left with a member that now carries a different operation.
func (m *Model) dissolveFolds(hashes []string) {
	for _, hash := range hashes {
		change := m.editMap[hash]
		if change == nil || change.Operation != gitops.ForgeCombine {
			continue
		}
		members := append([]plumbing.Hash{change.OriginalHash}, change.CombineGroup...)
		for _, member := range members {
			if other := m.editMap[member.String()]; other != nil && other.Operation == gitops.ForgeCombine {
				m.removeChange(member.String())
			}
		}
	}
}

func (m Model) selectedCommitInfos() []gitops.CommitInfo {
	selected := make([]gitops.CommitInfo, 0)
	for _, commit := range m.commits {
		if m.selectedCommits[commit.Hash.String()] {
			selected = append(selected, commit)
		}
	}
	return selected
}

func (m *Model) toggleDropForCommits(commits []gitops.CommitInfo) {
	if len(commits) == 0 {
		return
	}

	allDropped := true
	for _, commit := range commits {
		change := m.editMap[commit.Hash.String()]
		if change == nil || change.Operation != gitops.ForgeDrop {
			allDropped = false
			break
		}
	}

	for _, commit := range commits {
		hash := commit.Hash.String()
		if allDropped {
			if change := m.editMap[hash]; change != nil && change.Operation == gitops.ForgeDrop {
				m.removeChange(hash)
			}
			continue
		}
		m.dissolveFolds([]string{hash})
		m.setChange(gitops.ForgeChange{
			OriginalHash: commit.Hash,
			Operation:    gitops.ForgeDrop,
		})
	}
}

func (m *Model) toggleCombineForCommits(commits []gitops.CommitInfo, anchor plumbing.Hash) {
	if len(commits) < 2 {
		return
	}

	combineGroup := make([]plumbing.Hash, len(commits))
	for i, commit := range commits {
		combineGroup[i] = commit.Hash
	}
	if !slices.Contains(combineGroup, anchor) {
		return
	}

	allCombined := true
	for _, commit := range commits {
		change := m.editMap[commit.Hash.String()]
		if change == nil || change.Operation != gitops.ForgeCombine || !slices.Equal(change.CombineGroup, combineGroup) || change.CombineAnchor != anchor {
			allCombined = false
			break
		}
	}

	if !allCombined {
		hashes := make([]string, len(commits))
		for i, commit := range commits {
			hashes[i] = commit.Hash.String()
		}
		m.dissolveFolds(hashes)
	}
	for _, commit := range commits {
		hash := commit.Hash.String()
		if allCombined {
			if change := m.editMap[hash]; change != nil && change.Operation == gitops.ForgeCombine {
				m.removeChange(hash)
			}
			continue
		}
		m.setChange(gitops.ForgeChange{
			OriginalHash:  commit.Hash,
			Operation:     gitops.ForgeCombine,
			CombineGroup:  append([]plumbing.Hash(nil), combineGroup...),
			CombineAnchor: anchor,
		})
	}
}

func (m *Model) shortenMessageForCommits(commits []gitops.CommitInfo) {
	for _, commit := range commits {
		hash := commit.Hash.String()
		existing := m.editMap[hash]
		if existing != nil && (existing.Operation == gitops.ForgeDrop || existing.Operation == gitops.ForgeCombine) {
			continue
		}

		effectiveMsg := commit.Message
		if existing != nil && existing.NewMessage != "" {
			effectiveMsg = existing.NewMessage
		}

		if !strings.Contains(effectiveMsg, "\n") {
			continue
		}

		firstLine := strings.Split(effectiveMsg, "\n")[0]

		var change gitops.ForgeChange
		if existing != nil {
			change = *existing
		} else {
			change = gitops.ForgeChange{OriginalHash: commit.Hash}
		}
		change.NewMessage = firstLine

		m.setChange(change)
	}
}

func (m Model) foldDisplayIndex() foldDisplayIndex {
	index := foldDisplayIndex{ByHash: make(map[string]foldDisplay)}
	seen := make(map[string]bool)

	addGroup := func(change *gitops.ForgeChange) {
		if change == nil || change.Operation != gitops.ForgeCombine {
			return
		}
		hashes := append([]plumbing.Hash(nil), change.CombineGroup...)
		if len(hashes) == 0 {
			hashes = []plumbing.Hash{change.OriginalHash}
		}
		key := combineGroupKey(hashes)
		if seen[key] {
			return
		}
		seen[key] = true

		id := len(index.Groups) + 1
		group := foldDisplay{
			ID:     id,
			Label:  fmt.Sprintf("[fold %d] ", id),
			Color:  foldColors[(id-1)%len(foldColors)],
			Hashes: hashes,
		}
		index.Groups = append(index.Groups, group)
		for _, hash := range hashes {
			if _, ok := index.ByHash[hash.String()]; !ok {
				index.ByHash[hash.String()] = group
			}
		}
	}

	for _, commit := range m.commits {
		addGroup(m.editMap[commit.Hash.String()])
	}
	for i := range m.editQueue {
		addGroup(&m.editQueue[i])
	}

	return index
}

func (m *Model) rebuildEditMap() {
	m.editMap = make(map[string]*gitops.ForgeChange)
	for i := range m.editQueue {
		m.editMap[m.editQueue[i].OriginalHash.String()] = &m.editQueue[i]
	}
}

func combineGroupKey(hashes []plumbing.Hash) string {
	parts := make([]string, len(hashes))
	for i, hash := range hashes {
		parts[i] = hash.String()
	}
	return strings.Join(parts, ",")
}

func shortHashList(hashes []plumbing.Hash) string {
	parts := make([]string, len(hashes))
	for i, hash := range hashes {
		parts[i] = hash.String()[:7]
	}
	return strings.Join(parts, ", ")
}
