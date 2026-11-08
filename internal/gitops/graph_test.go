package gitops

import "testing"

func TestParseGraphRowsKeepsConnectorRows(t *testing.T) {
	output := "* " + graphCommitMarker + "1111111111111111111111111111111111111111\n" +
		"|\\  \n" +
		"| * " + graphCommitMarker + "2222222222222222222222222222222222222222\n"

	graph := ParseGraphRows(output)
	if len(graph.Rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(graph.Rows))
	}
	if !graph.Rows[0].IsCommit || graph.Rows[0].Prefix != "* " {
		t.Fatalf("first row = %+v, want commit row", graph.Rows[0])
	}
	if graph.Rows[1].IsCommit || graph.Rows[1].Prefix != "|\\  " {
		t.Fatalf("second row = %+v, want connector row", graph.Rows[1])
	}
	if !graph.Rows[2].IsCommit || graph.Rows[2].Prefix != "| * " {
		t.Fatalf("third row = %+v, want nested commit row", graph.Rows[2])
	}
}
