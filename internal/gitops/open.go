package gitops

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-billy/v5/osfs"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"github.com/go-git/go-git/v5/storage/filesystem/dotgit"
)

// repoLayout is where git keeps a repository's pieces.
type repoLayout struct {
	// worktree is the working tree root, empty for a bare repository.
	worktree string
	// gitDir is this worktree's git directory (.git/worktrees/<name> for a
	// linked worktree).
	gitDir string
	// commonDir holds the objects, refs and config shared by all worktrees.
	commonDir string
}

// locateRepository asks git itself where the repository containing path
// lives, so every layout git accepts (subdirectories, linked worktrees, bare
// repositories, GIT_DIR) is found the same way git finds it.
func locateRepository(path string) (repoLayout, error) {
	out, err := execGit(path, nil, nil, "rev-parse", "--is-bare-repository", "--absolute-git-dir")
	if err != nil {
		var gitErr *gitError
		if errors.As(err, &gitErr) && strings.Contains(gitErr.stderr, "not a git repository") {
			return repoLayout{}, ErrNotAGitRepository
		}
		return repoLayout{}, fmt.Errorf("failed to open repository: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		return repoLayout{}, fmt.Errorf("failed to open repository: unexpected rev-parse output %q", out)
	}
	layout := repoLayout{gitDir: lines[1], commonDir: lines[1]}
	if common, err := os.ReadFile(filepath.Join(layout.gitDir, "commondir")); err == nil {
		layout.commonDir = strings.TrimSpace(string(common))
		if !filepath.IsAbs(layout.commonDir) {
			layout.commonDir = filepath.Join(layout.gitDir, layout.commonDir)
		}
	}
	if lines[0] != "true" {
		top, err := execGit(path, nil, nil, "rev-parse", "--show-toplevel")
		if err != nil {
			return repoLayout{}, fmt.Errorf("failed to open repository: %w", err)
		}
		layout.worktree = strings.TrimSpace(top)
	}
	return layout, nil
}

// shallowCommits returns the commits a shallow clone cut off below, or nil
// for a complete repository.
func (r *Repository) shallowCommits() (map[plumbing.Hash]bool, error) {
	data, err := os.ReadFile(filepath.Join(r.layout.commonDir, "shallow"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read shallow clone boundary: %w", err)
	}
	shallow := make(map[plumbing.Hash]bool)
	for _, line := range strings.Fields(string(data)) {
		shallow[plumbing.NewHash(line)] = true
	}
	return shallow, nil
}

// open builds the go-git view of the repository from its layout.
func (l repoLayout) open() (*git.Repository, error) {
	var dot billy.Filesystem = osfs.New(l.gitDir)
	if l.commonDir != l.gitDir {
		dot = dotgit.NewRepositoryFilesystem(dot, osfs.New(l.commonDir))
	}
	var worktree billy.Filesystem
	if l.worktree != "" {
		worktree = osfs.New(l.worktree)
	}
	repo, err := git.Open(tolerantStorage{filesystem.NewStorage(dot, cache.NewObjectLRUDefault())}, worktree)
	if err != nil {
		return nil, fmt.Errorf("failed to open repository: %w", err)
	}
	return repo, nil
}

// harmlessExtensions change nothing about how objects and refs are stored,
// which is all go-git is used for here (git itself handles the working
// tree), yet go-git refuses to open repositories that declare them.
// worktreeConfig is set by `git sparse-checkout`.
var harmlessExtensions = map[string]bool{
	"worktreeconfig":  true,
	"preciousobjects": true,
	"noop":            true,
	"noop-v1":         true,
}

// unsupportedExtensions explain the layouts go-git cannot read at all.
var unsupportedExtensions = map[string]string{
	"refstorage":   "repositories using the reftable ref format are not supported; convert with `git refs migrate --ref-format=files`",
	"objectformat": "SHA-256 repositories are not supported",
}

// tolerantStorage hides harmless extensions from go-git's repository format
// check and never writes the repository config, since the config it reads
// is missing those extensions.
type tolerantStorage struct {
	*filesystem.Storage
}

func (s tolerantStorage) Config() (*config.Config, error) {
	cfg, err := s.Storage.Config()
	if err != nil || cfg.Raw == nil || !cfg.Raw.HasSection("extensions") {
		return cfg, err
	}
	section := cfg.Raw.Section("extensions")
	kept := section.Options[:0]
	for _, option := range section.Options {
		name := strings.ToLower(option.Key)
		if reason, ok := unsupportedExtensions[name]; ok && !(name == "objectformat" && strings.EqualFold(option.Value, "sha1")) {
			return nil, errors.New(reason)
		}
		if !harmlessExtensions[name] {
			kept = append(kept, option)
		}
	}
	section.Options = kept
	return cfg, nil
}

func (s tolerantStorage) SetConfig(*config.Config) error {
	return errors.New("git-backtrack does not write repository config through go-git")
}
