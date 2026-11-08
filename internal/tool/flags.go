package tool

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
)

// failureResponse is what a command prints when it cannot even start, and
// what list and backups print when they fail: the ref and commit list had
// resolved by then, if any, and the errors.
type failureResponse struct {
	OK     bool    `json:"ok"`
	Ref    string  `json:"ref,omitempty"`
	Head   string  `json:"head,omitempty"`
	Errors []Error `json:"errors"`
}

// parseFlags parses a command's arguments. When it returns done, the command
// must exit with status: a malformed invocation was reported as a JSON
// invalid_flag error (status 2), or -h/--help printed the tool contract
// (status 0). positional receives each argument that is not a flag; nil
// rejects them.
func parseFlags(fs *flag.FlagSet, args []string, stdout io.Writer, positional func(string) error) (status int, done bool) {
	fs.SetOutput(io.Discard)
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				writeJSON(stdout, toolHelp(), wantsCompact(args))
				return 0, true
			}
			return invalidInvocation(stdout, args, "invalid_flag", err.Error())
		}
		// flag stops at the first non-flag argument; hand it over and keep
		// parsing the flags after it.
		rest = fs.Args()
		if len(rest) == 0 {
			return 0, false
		}
		err := fmt.Errorf("unexpected argument %q", rest[0])
		if positional != nil {
			err = positional(rest[0])
		}
		if err != nil {
			return invalidInvocation(stdout, args, "invalid_flag", err.Error())
		}
		rest = rest[1:]
	}
}

func invalidInvocation(stdout io.Writer, args []string, code, message string) (int, bool) {
	writeJSON(stdout, failureResponse{OK: false, Errors: []Error{errorObject(code, message)}}, wantsCompact(args))
	return 2, true
}

func wantsCompact(args []string) bool {
	return slices.ContainsFunc(args, func(arg string) bool {
		return arg == "--compact" || arg == "-compact" || arg == "--compact=true" || arg == "-compact=true"
	})
}

// flagSet reports whether name was given explicitly on the command line.
func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}
