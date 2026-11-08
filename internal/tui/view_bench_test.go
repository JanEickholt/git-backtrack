package tui

import (
	"fmt"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/list"
	"github.com/go-git/go-git/v5/plumbing"

	"github.com/Jan/git-backtrack/internal/gitops"
)

// BenchmarkListView30k draws the overview of a 30k-commit history, which
// happens on every keypress.
func BenchmarkListView30k(b *testing.B) {
	const n = 30000
	commits := make([]gitops.CommitInfo, n)
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range commits {
		commits[i] = gitops.CommitInfo{
			Hash:        plumbing.NewHash(fmt.Sprintf("%040x", n-i)),
			AuthorName:  "Dev",
			AuthorEmail: "dev@example.com",
			AuthorDate:  start.Add(time.Duration(n-i) * time.Minute),
			Message:     fmt.Sprintf("commit %d", n-i),
		}
		if i+1 < n {
			commits[i].Parents = []plumbing.Hash{plumbing.NewHash(fmt.Sprintf("%040x", n-i-1))}
		}
	}
	items := make([]list.Item, n)
	for i := range commits {
		items[i] = commitItem{commit: commits[i]}
	}
	m := Model{
		state:           ViewList,
		list:            list.New(items, commitDelegate{}, 160, 50),
		width:           160,
		height:          50,
		keys:            defaultKeyMap(),
		editMap:         map[string]*gitops.ForgeChange{},
		selectedCommits: map[string]bool{},
		options:         Options{PlainView: true},
	}
	m.setCommits(commits)
	for b.Loop() {
		_ = m.View()
	}
}
