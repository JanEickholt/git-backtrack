package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/Jan/git-backtrack/internal/gitops"
)

func renderTestCommit() gitops.CommitInfo {
	return gitops.CommitInfo{
		Hash:        plumbing.NewHash("1111111111111111111111111111111111111111"),
		ShortHash:   "1111111",
		AuthorName:  "Jan",
		AuthorEmail: "jan@example.com",
		AuthorDate:  time.Date(2024, 1, 2, 3, 4, 0, 0, time.FixedZone("test", 2*60*60)),
		Additions:   8,
		Deletions:   12,
		Message:     "message\n\nbody",
	}
}

func TestRenderCommitLineColumns(t *testing.T) {
	oldLocal := time.Local
	t.Cleanup(func() { time.Local = oldLocal })
	time.Local = time.FixedZone("local", -5*60*60)
	commit := renderTestCommit()

	for _, tc := range []struct {
		name      string
		layout    rowLayout
		want      []string
		forbidden []string
	}{
		{"aligned columns", rowLayout{width: 120, authorWidth: 8, statWidth: 4, showTimezone: true, showLineDiffs: true},
			[]string{"Jan       2024-01-02 03:04 +0200", "  +8  -12  message"}, []string{"body"}},
		{"local time without offset", rowLayout{width: 120, authorWidth: 3, statWidth: 4},
			[]string{"2024-01-01 20:04  message"}, []string{"+0200", "-0500", "+8"}},
		{"email", rowLayout{width: 120, authorWidth: 21, showEmail: true},
			[]string{"Jan <jan@example.com>"}, nil},
		{"narrow row truncates the subject", rowLayout{width: 37, authorWidth: 3},
			[]string{"me..."}, []string{"message"}},
	} {
		line := renderCommitLine(commit, tc.layout)
		for _, want := range tc.want {
			if !strings.Contains(line, want) {
				t.Errorf("%s: %q lacks %q", tc.name, line, want)
			}
		}
		for _, forbidden := range tc.forbidden {
			if strings.Contains(line, forbidden) {
				t.Errorf("%s: %q contains %q", tc.name, line, forbidden)
			}
		}
	}
}

func TestColumnFormatting(t *testing.T) {
	if author := formatAuthorColumn("Jan", 8); author != "Jan     " {
		t.Fatalf("author column = %q, want Jan padded to 8", author)
	}
	if author := formatAuthorColumn("Jan Eickholt", 8); author != "Jan E..." {
		t.Fatalf("author column = %q, want a truncated name", author)
	}
	commits := []gitops.CommitInfo{{Additions: 8, Deletions: 12}, {Additions: 1234}, {}}
	if width := statColumnWidth(commits); width != 5 {
		t.Fatalf("stat width = %d, want 5 for +1234", width)
	}
	if stat := formatStat("+", 8, true, 5); stat != "   +8" {
		t.Fatalf("stat = %q", stat)
	}
	if stat := formatStat("-", 0, false, 3); stat != " -?" {
		t.Fatalf("unloaded stat = %q, want -? right-aligned", stat)
	}
}

func TestRenderGraphPrefixFitsTheRow(t *testing.T) {
	prefix := truncateForWidth(strings.Repeat("| ", 20), 10)
	if line := renderGraphPrefix(prefix, defaultGraphStyle(), false); len(line) > 10 {
		t.Fatalf("prefix len = %d, want <= 10: %q", len(line), line)
	}
}

func TestRowStartMarksCursorAndSelection(t *testing.T) {
	for _, tc := range []struct {
		highlight, selected bool
		want                string
	}{
		{false, false, "      "},
		{false, true, "  [x] "},
		{true, false, ">     "},
		{true, true, "> [x] "},
	} {
		if got := rowStart(tc.highlight, tc.selected); got != tc.want {
			t.Errorf("rowStart(%v, %v) = %q, want %q", tc.highlight, tc.selected, got, tc.want)
		}
	}
}
