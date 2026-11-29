package gitsync

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

// Config holds the Git repository synchronization settings.
type Config struct {
	RepoURL string
	Branch  string
	Token   string
}

// Syncer clones or pulls a Git repository into a target content directory purely in Go.
type Syncer struct {
	mu sync.Mutex
}

// NewSyncer creates a new Syncer.
func NewSyncer() *Syncer {
	return &Syncer{}
}

// Sync clones cfg.RepoURL into targetDir (or pulls latest changes if already cloned
// from the same URL). Returns a short human-readable status message.
func (s *Syncer) Sync(targetDir string, cfg Config) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	repoURL := strings.TrimSpace(cfg.RepoURL)
	if repoURL == "" {
		return "", errors.New("repository URL is required")
	}

	absTarget, err := filepath.Abs(targetDir)
	if err != nil {
		return "", err
	}

	var auth *githttp.BasicAuth
	if tok := strings.TrimSpace(cfg.Token); tok != "" {
		auth = &githttp.BasicAuth{
			Username: "git",
			Password: tok,
		}
	}

	// If targetDir is already a git repo pointing at the same URL, try pulling in place.
	if repo, err := git.PlainOpen(absTarget); err == nil {
		if sameOrigin(repo, repoURL) {
			if msg, err := pullRepo(repo, cfg.Branch, auth); err == nil {
				return msg, nil
			}
		}
	}

	// Otherwise perform a clean clone into a sibling temp directory, then swap atomically.
	parent := filepath.Dir(absTarget)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", fmt.Errorf("create parent dir: %w", err)
	}
	tmpDir, err := os.MkdirTemp(parent, ".hexkey-sync-*")
	if err != nil {
		return "", fmt.Errorf("create temp clone dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	cloneOpts := &git.CloneOptions{
		URL:          repoURL,
		Auth:         auth,
		SingleBranch: true,
		Depth:        1,
	}
	if branch := strings.TrimSpace(cfg.Branch); branch != "" {
		cloneOpts.ReferenceName = plumbing.NewBranchReferenceName(branch)
	}

	repo, err := git.PlainClone(tmpDir, false, cloneOpts)
	if err != nil {
		return "", fmt.Errorf("git clone failed: %w", err)
	}

	// Swap targetDir safely: move old aside, move tmpDir in, then remove old.
	backupDir := absTarget + ".old-sync"
	_ = os.RemoveAll(backupDir)
	hadOld := false
	if _, err := os.Stat(absTarget); err == nil {
		if err := os.Rename(absTarget, backupDir); err != nil {
			return "", fmt.Errorf("replace content dir: %w", err)
		}
		hadOld = true
	}

	if err := os.Rename(tmpDir, absTarget); err != nil {
		if hadOld {
			_ = os.Rename(backupDir, absTarget)
		}
		return "", fmt.Errorf("move cloned repo into place: %w", err)
	}
	if hadOld {
		_ = os.RemoveAll(backupDir)
	}

	return headSummary(repo, "Cloned"), nil
}

func sameOrigin(repo *git.Repository, wantURL string) bool {
	rem, err := repo.Remote("origin")
	if err != nil || rem == nil || len(rem.Config().URLs) == 0 {
		return false
	}
	return strings.TrimSuffix(strings.TrimSpace(rem.Config().URLs[0]), "/") == strings.TrimSuffix(wantURL, "/")
}

func pullRepo(repo *git.Repository, branch string, auth *githttp.BasicAuth) (string, error) {
	wt, err := repo.Worktree()
	if err != nil {
		return "", err
	}
	pullOpts := &git.PullOptions{
		RemoteName: "origin",
		Auth:       auth,
		Force:      true,
	}
	if b := strings.TrimSpace(branch); b != "" {
		pullOpts.ReferenceName = plumbing.NewBranchReferenceName(b)
		pullOpts.SingleBranch = true
	}
	err = wt.Pull(pullOpts)
	if errors.Is(err, git.NoErrAlreadyUpToDate) {
		return headSummary(repo, "Already up to date"), nil
	}
	if err != nil {
		return "", err
	}
	return headSummary(repo, "Updated"), nil
}

func headSummary(repo *git.Repository, verb string) string {
	ref, err := repo.Head()
	if err != nil {
		return verb
	}
	short := ref.Hash().String()
	if len(short) > 7 {
		short = short[:7]
	}
	return fmt.Sprintf("%s (%s)", verb, short)
}
