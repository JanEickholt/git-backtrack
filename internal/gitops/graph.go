package gitops

import (
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
)

const graphCommitMarker = "\x1e"

type GraphRow struct {
	Prefix      string
	CommitHash  plumbing.Hash
	CommitIndex int
	IsCommit    bool
}

type Graph struct {
	Rows       []GraphRow
	CommitRows []int
}

func ParseGraphRows(output string) *Graph {
	graph := &Graph{}
	lines := strings.Split(strings.TrimRight(output, "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return graph
	}

	for _, line := range lines {
		markerIndex := strings.Index(line, graphCommitMarker)
		if markerIndex == -1 {
			graph.Rows = append(graph.Rows, GraphRow{
				Prefix:      line,
				CommitIndex: -1,
			})
			continue
		}

		hashText := strings.TrimSpace(line[markerIndex+len(graphCommitMarker):])
		row := GraphRow{
			Prefix:      line[:markerIndex],
			CommitHash:  plumbing.NewHash(hashText),
			CommitIndex: -1,
			IsCommit:    true,
		}
		graph.CommitRows = append(graph.CommitRows, len(graph.Rows))
		graph.Rows = append(graph.Rows, row)
	}

	return graph
}

func (g *Graph) AttachCommitIndexes(commits []CommitInfo) {
	if g == nil {
		return
	}
	hashToIndex := make(map[plumbing.Hash]int, len(commits))
	for i, commit := range commits {
		hashToIndex[commit.Hash] = i
	}

	g.CommitRows = g.CommitRows[:0]
	for i := range g.Rows {
		if !g.Rows[i].IsCommit {
			g.Rows[i].CommitIndex = -1
			continue
		}
		commitIndex, ok := hashToIndex[g.Rows[i].CommitHash]
		if !ok {
			g.Rows[i].CommitIndex = -1
			continue
		}
		g.Rows[i].CommitIndex = commitIndex
		g.CommitRows = append(g.CommitRows, i)
	}
}

func BuildGraph(commits []CommitInfo) *Graph {
	graph := &Graph{
		Rows:       make([]GraphRow, 0, len(commits)),
		CommitRows: make([]int, 0, len(commits)),
	}
	for i, commit := range commits {
		graph.Rows = append(graph.Rows, GraphRow{
			Prefix:      "* ",
			CommitHash:  commit.Hash,
			CommitIndex: i,
			IsCommit:    true,
		})
		graph.CommitRows = append(graph.CommitRows, i)
	}
	return graph
}
