package tool

import (
	"fmt"
	"strings"
	"time"

	"github.com/Jan/git-backtrack/internal/gitops"
)

// ProjectedListResponse is the --fields variant of ListResponse: each commit
// object carries only the requested keys.
type ProjectedListResponse struct {
	OK        bool             `json:"ok"`
	Ref       string           `json:"ref"`
	Head      string           `json:"head"`
	Branch    string           `json:"branch,omitempty"`
	Total     int              `json:"total"`
	Limit     int              `json:"limit,omitempty"`
	Offset    int              `json:"offset,omitempty"`
	Remaining int              `json:"remaining,omitempty"`
	Truncated bool             `json:"truncated,omitempty"`
	Commits   []map[string]any `json:"commits"`
	Errors    []Error          `json:"errors,omitempty"`
}

var listFieldNames = []string{
	"hash", "short_hash", "parents", "author_name", "author_email",
	"author_date", "subject", "message", "additions", "deletions",
}

type fieldProjection map[string]bool

func parseListFields(value string) (fieldProjection, *listFilterError) {
	projection := make(fieldProjection)
	for _, raw := range strings.Split(value, ",") {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" {
			continue
		}
		if !containsString(listFieldNames, name) {
			return nil, &listFilterError{
				code:    "invalid_field",
				message: fmt.Sprintf("unknown field %q, valid fields: %s", name, strings.Join(listFieldNames, ", ")),
			}
		}
		projection[name] = true
	}
	if len(projection) == 0 {
		return nil, &listFilterError{code: "invalid_field", message: "--fields requires at least one field name"}
	}
	return projection, nil
}

// wantsStats reports whether the projection needs per-commit diff stats;
// requesting additions/deletions implies --stats so agents do not need both
// flags to get usable numbers.
func (p fieldProjection) wantsStats() bool {
	return p["additions"] || p["deletions"]
}

func jsonProjectedCommits(commits []gitops.CommitInfo, projection fieldProjection) []map[string]any {
	out := make([]map[string]any, 0, len(commits))
	for _, commit := range commits {
		entry := make(map[string]any, len(projection))
		if projection["hash"] {
			entry["hash"] = strings.ToLower(commit.Hash.String())
		}
		if projection["short_hash"] {
			entry["short_hash"] = commit.ShortHash
		}
		if projection["parents"] {
			parents := make([]string, len(commit.Parents))
			for i, parent := range commit.Parents {
				parents[i] = strings.ToLower(parent.String())
			}
			entry["parents"] = parents
		}
		if projection["author_name"] {
			entry["author_name"] = commit.AuthorName
		}
		if projection["author_email"] {
			entry["author_email"] = commit.AuthorEmail
		}
		if projection["author_date"] {
			entry["author_date"] = commit.AuthorDate.Format(time.RFC3339)
		}
		if projection["subject"] {
			entry["subject"] = commitSubject(commit.Message)
		}
		if projection["message"] {
			entry["message"] = commit.Message
		}
		if projection["additions"] {
			entry["additions"] = commit.Additions
		}
		if projection["deletions"] {
			entry["deletions"] = commit.Deletions
		}
		out = append(out, entry)
	}
	return out
}
