package tool

import (
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Jan/git-backtrack/internal/gitops"
)

type BackupEntry struct {
	Name string `json:"name"`
	Ref  string `json:"ref"`
	// Kind is "rewrite" for backups taken by apply and "restore" for the
	// undo backups taken by restore.
	Kind      string `json:"kind"`
	CreatedAt string `json:"created_at,omitempty"`
}

type BackupsResponse struct {
	OK      bool          `json:"ok"`
	Backups []BackupEntry `json:"backups"`
}

type RestoreResponse struct {
	OK            bool      `json:"ok"`
	BackupRef     string    `json:"backup_ref,omitempty"`
	UndoBackupRef string    `json:"undo_backup_ref,omitempty"`
	RestoredRefs  []string  `json:"restored_refs,omitempty"`
	Warnings      []Warning `json:"warnings,omitempty"`
	Errors        []Error   `json:"errors,omitempty"`
}

func runBackups(args []string, stdout io.Writer, stderr io.Writer) int {
	fs := flag.NewFlagSet("backups", flag.ContinueOnError)
	repoPath := fs.String("path", ".", "path to git repository")
	_ = fs.Bool("json", true, "emit JSON")
	compact := fs.Bool("compact", false, "emit JSON on a single line")
	if status, done := parseFlags(fs, args, stdout, nil); done {
		return status
	}

	repo, err := gitops.Open(*repoPath)
	if err != nil {
		writeJSON(stdout, failureResponse{Errors: []Error{errorObject("open_repository_failed", err.Error())}}, *compact)
		return 1
	}
	rewriter := gitops.NewHistoryRewriter(repo)
	backups, err := rewriter.ListBackups()
	if err != nil {
		writeJSON(stdout, failureResponse{Errors: []Error{errorObject("list_backups_failed", err.Error())}}, *compact)
		return 1
	}

	writeJSON(stdout, BackupsResponse{OK: true, Backups: backupEntries(backups)}, *compact)
	return 0
}

func runRestore(args []string, stdout io.Writer, stderr io.Writer) int {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	repoPath := fs.String("path", ".", "path to git repository")
	yes := fs.Bool("yes", false, "confirm history rewrite")
	force := fs.Bool("force", false, "also reset branches that moved or were deleted after the backup")
	backupArg := fs.String("backup", "", "backup name or full ref to restore")
	refArg := fs.String("ref", "", "branch to checkout after restore")
	_ = fs.Bool("json", true, "emit JSON")
	compact := fs.Bool("compact", false, "emit JSON on a single line")
	if status, done := parseFlags(fs, args, stdout, nil); done {
		return status
	}

	if !*yes {
		writeJSON(stdout, RestoreResponse{OK: false, Errors: []Error{errorObject("confirmation_required", "restore requires --yes")}}, *compact)
		return 1
	}

	repo, err := gitops.Open(*repoPath)
	if err != nil {
		writeJSON(stdout, RestoreResponse{OK: false, Errors: []Error{errorObject("open_repository_failed", err.Error())}}, *compact)
		return 1
	}
	rewriter := gitops.NewHistoryRewriter(repo)

	backupPrefix, backupErr := resolveBackupPrefix(rewriter, *backupArg)
	if backupErr != nil {
		writeJSON(stdout, RestoreResponse{OK: false, Errors: []Error{errorObject(backupErr.code, backupErr.message)}}, *compact)
		return 1
	}
	if *refArg != "" {
		branches, err := repo.ListBranches()
		if err != nil || !containsString(branches, *refArg) {
			writeJSON(stdout, RestoreResponse{OK: false, BackupRef: backupPrefix, Errors: []Error{errorObject("ref_not_checked_out", fmt.Sprintf("branch %q does not exist; nothing was restored", *refArg))}}, *compact)
			return 1
		}
	}

	restored, err := rewriter.RestoreFromBackup(backupPrefix, *force)
	if err != nil {
		writeJSON(stdout, RestoreResponse{OK: false, BackupRef: backupPrefix, Errors: []Error{errorObject("restore_failed", err.Error())}}, *compact)
		return 1
	}
	warnings := make([]Warning, 0, len(restored.Skipped)+len(restored.Recreated))
	for _, ref := range restored.Skipped {
		warnings = append(warnings, Warning{Code: "branch_not_restored", Message: ref.Ref + " was not restored: " + ref.Reason})
	}
	for _, ref := range restored.Recreated {
		warnings = append(warnings, Warning{Code: "branch_recreated_without_undo", Message: ref + " was recreated. Undo will leave it in place."})
	}
	if len(restored.Restored) == 0 {
		writeJSON(stdout, RestoreResponse{OK: false, BackupRef: backupPrefix, Warnings: warnings, Errors: []Error{errorObject("nothing_restored", "no branch of the backup was restored; see warnings")}}, *compact)
		return 1
	}

	if *refArg != "" {
		if err := repo.SwitchBranch(*refArg); err != nil {
			writeJSON(stdout, RestoreResponse{OK: false, BackupRef: backupPrefix, UndoBackupRef: restored.UndoBackup, RestoredRefs: restored.Restored, Warnings: warnings, Errors: []Error{errorObject("ref_not_checked_out", err.Error())}}, *compact)
			return 1
		}
	}

	writeJSON(stdout, RestoreResponse{OK: true, BackupRef: backupPrefix, UndoBackupRef: restored.UndoBackup, RestoredRefs: restored.Restored, Warnings: warnings}, *compact)
	return 0
}

const backupRefPrefix = "refs/backtrack-backup/"

func backupEntries(backups []string) []BackupEntry {
	entries := make([]BackupEntry, 0, len(backups))
	for _, backup := range backups {
		name := strings.TrimPrefix(backup, backupRefPrefix)
		entry := BackupEntry{Name: name, Ref: backup, Kind: "rewrite"}
		if gitops.IsRestoreBackup(backup) {
			entry.Kind = "restore"
		}
		stamp := name
		if len(stamp) > len("20060102-150405") {
			stamp = stamp[:len("20060102-150405")]
		}
		if parsed, err := time.ParseInLocation("20060102-150405", stamp, time.Local); err == nil {
			entry.CreatedAt = parsed.UTC().Format(time.RFC3339)
		}
		entries = append(entries, entry)
	}
	return entries
}

type backupResolveError struct {
	code    string
	message string
}

func (e *backupResolveError) Error() string {
	return e.message
}

// resolveBackupPrefix resolves a user-supplied backup identifier (bare name,
// full ref, or full ref with branch suffix) to the canonical backup prefix
// refs/backtrack-backup/<name> and validates it exists in the repository.
func resolveBackupPrefix(rewriter *gitops.HistoryRewriter, backupArg string) (string, *backupResolveError) {
	backups, err := rewriter.ListBackups()
	if err != nil {
		return "", &backupResolveError{code: "list_backups_failed", message: err.Error()}
	}
	if len(backups) == 0 {
		return "", &backupResolveError{code: "no_backups_found", message: "no backtrack backups exist in this repository"}
	}

	backupSet := make(map[string]bool, len(backups))
	for _, backup := range backups {
		backupSet[backup] = true
	}

	if backupArg == "" {
		latest, err := rewriter.LatestBackup()
		if err != nil {
			return "", &backupResolveError{code: "no_backups_found", message: err.Error()}
		}
		return latest, nil
	}

	name := strings.TrimSpace(backupArg)
	name = strings.TrimPrefix(name, backupRefPrefix)
	if idx := strings.Index(name, "/"); idx > 0 {
		name = name[:idx]
	}
	prefix := backupRefPrefix + name
	if !backupSet[prefix] {
		return "", &backupResolveError{code: "backup_not_found", message: fmt.Sprintf("backup %q not found", backupArg)}
	}
	return prefix, nil
}
