package tool

import (
	"os"
	"regexp"
	"testing"
)

// Every error/warning code literal emitted by tool mode must be listed in
// help --json so agents can rely on the documented contract.
func TestHelpDocumentsAllEmittedCodes(t *testing.T) {
	help := toolHelp()
	documented := map[string]bool{}
	for _, code := range append(append([]string{}, help.ErrorCodes...), help.WarningCodes...) {
		documented[code] = true
	}
	pattern := regexp.MustCompile(`(?:errorObject\(|Code:\s*|code:\s*|code\s*=\s*)"([a-z]+(?:_[a-z]+)+)"`)
	// Engine refusals pass through unchanged, so their codes count too.
	for _, file := range []string{"tool.go", "list_fields.go", "plan_dates.go", "../gitops/engine.go"} {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		for _, match := range pattern.FindAllStringSubmatch(string(src), -1) {
			if !documented[match[1]] {
				t.Errorf("%s emits code %q that help --json does not document", file, match[1])
			}
		}
	}
}
