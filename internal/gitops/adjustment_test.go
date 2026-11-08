package gitops

import (
	"testing"
	"time"
)

func TestParseAdjustment(t *testing.T) {
	duration, ok := ParseAdjustment("+2h")
	if !ok {
		t.Fatalf("parseDuration returned ok=false")
	}
	if duration != 2*time.Hour {
		t.Fatalf("duration = %s, want 2h", duration)
	}

	duration, ok = ParseAdjustment("-30m")
	if !ok {
		t.Fatalf("parseDuration returned ok=false")
	}
	if duration != -30*time.Minute {
		t.Fatalf("duration = %s, want -30m", duration)
	}
}

func TestParseAdjustmentAcceptsCompoundExpressions(t *testing.T) {
	duration, ok := ParseAdjustment("5000s + 1000s + 1h")
	if !ok {
		t.Fatalf("parseDuration returned ok=false")
	}
	if duration != 9600*time.Second {
		t.Fatalf("duration = %s, want 9600s", duration)
	}

	duration, ok = ParseAdjustment("1h - 30m + 15sec")
	if !ok {
		t.Fatalf("parseDuration returned ok=false")
	}
	if duration != 30*time.Minute+15*time.Second {
		t.Fatalf("duration = %s, want 30m15s", duration)
	}
}

func TestParseAdjustmentRejectsTrailingInput(t *testing.T) {
	for _, input := range []string{"5000s + nope", "1h trailing", "1h +", "1h + 2"} {
		if duration, ok := ParseAdjustment(input); ok {
			t.Fatalf("ParseAdjustment(%q) = %s, true; want false", input, duration)
		}
	}
}
