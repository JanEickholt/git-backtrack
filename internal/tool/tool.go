// Package tool is git-backtrack's JSON command interface for scripts and
// agents: list commits, validate and apply rewrite plans, list and restore
// backups. Every command prints one JSON object on stdout and exits 0 (ok),
// 1 (refused or failed) or 2 (invalid invocation).
package tool

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
)

const minHashPrefixLength = 7

type Error struct {
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Hash    string   `json:"hash,omitempty"`
	Matches []string `json:"matches,omitempty"`
}

type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hash    string `json:"hash,omitempty"`
}

func Run(args []string, stdout io.Writer, stderr io.Writer) int {
	if len(args) == 0 {
		status, _ := invalidInvocation(stdout, args, "unknown_command", "missing command; run git-backtrack help --json")
		return status
	}

	switch args[0] {
	case "help":
		return runHelp(args[1:], stdout, stderr)
	case "list":
		return runList(args[1:], stdout, stderr)
	case "validate":
		return runValidate(args[1:], stdout, stderr)
	case "apply":
		return runApply(args[1:], stdout, stderr)
	case "backups":
		return runBackups(args[1:], stdout, stderr)
	case "restore":
		return runRestore(args[1:], stdout, stderr)
	default:
		status, _ := invalidInvocation(stdout, args, "unknown_command", fmt.Sprintf("unknown command %q; run git-backtrack help --json", args[0]))
		return status
	}
}

func runHelp(args []string, stdout io.Writer, stderr io.Writer) int {
	fs := flag.NewFlagSet("help", flag.ContinueOnError)
	_ = fs.Bool("json", true, "emit JSON")
	compact := fs.Bool("compact", false, "emit JSON on a single line")
	if status, done := parseFlags(fs, args, stdout, nil); done {
		return status
	}
	writeJSON(stdout, toolHelp(), *compact)
	return 0
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func writeJSON(w io.Writer, value any, compact bool) {
	encoder := json.NewEncoder(w)
	if !compact {
		encoder.SetIndent("", "  ")
	}
	_ = encoder.Encode(value)
}

func errorObject(code string, message string) Error {
	return Error{Code: code, Message: message}
}

func isFullHash(value string) bool {
	return len(value) == 40 && isHex(value)
}

func isHashPrefix(value string) bool {
	return len(value) >= minHashPrefixLength && len(value) <= 40 && isHex(value)
}

func isHex(value string) bool {
	for _, r := range value {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') {
			continue
		}
		return false
	}
	return true
}

func containsString(values []string, target string) bool {
	return slices.Contains(values, target)
}
