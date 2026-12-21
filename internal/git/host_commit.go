package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// BeginEdits pins the local branch and head before a sandboxed coder edits files.
// A new issue uses a unique branch. Archive callers supply their exact branch.
// Fixes reuse the verified branch already checked out by delivery.
func (m *WorktreeManager) BeginEdits(ctx context.Context, dir, repo, newBranch string) (string, func(context.Context, []string) error, error) {
	if err := m.lock(ctx); err != nil {
		return "", nil, err
	}
	defer m.mu.Unlock()
	if filepath.Dir(dir) != m.WorktreesDir() {
		return "", nil, errors.New("outside managed worktrees")
	}
	private, err := m.privateGitDirLocked(ctx, dir)
	if err != nil {
		return "", nil, err
	}
	if err = m.checkEditDir(ctx, dir, private); err != nil {
		return "", nil, err
	}
	checker := NewChecker(m.runGit)
	root, err := checker.VerifyRepository(ctx, dir, repo)
	if err != nil || filepath.Clean(root) != dir {
		return "", nil, errors.New("unverified edit workspace")
	}
	if newBranch != "" {
		if strings.HasSuffix(newBranch, "-") {
			token, err := newToken()
			if err != nil {
				return "", nil, err
			}
			newBranch += token
		}
		if err := ValidateBranchName(newBranch); err != nil {
			return "", nil, err
		}
		ref, err := m.runGit(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
		if err != nil || ref != "HEAD" {
			return "", nil, errors.New("expected detached edit workspace")
		}
		if _, err := m.runGit(ctx, dir, "switch", "--no-track", "-c", newBranch, "HEAD"); err != nil {
			return "", nil, err
		}
	}
	checkout, err := checker.VerifyCheckout(ctx, dir, repo, newBranch)
	if err != nil {
		return "", nil, err
	}
	if m.leases[dir] == nil {
		if m.editDirs == nil {
			m.editDirs = make(map[string]string)
		}
		m.editDirs[dir] = private
	}
	return checkout.Branch, func(ctx context.Context, files []string) error {
		return m.commitEdits(ctx, dir, repo, private, checkout, files)
	}, nil
}

func (m *WorktreeManager) commitEdits(ctx context.Context, dir, repo, private string, before VerifiedCheckout, files []string) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.checkEditDir(ctx, dir, private); err != nil {
		return err
	}
	run := func(args ...string) (string, error) { return m.runGit(ctx, dir, args...) }
	checker := NewChecker(m.runGit)
	root, err := checker.VerifyRepository(ctx, dir, repo)
	if err != nil || filepath.Clean(root) != dir {
		return errors.New("edit workspace identity changed")
	}
	branch, err := run("symbolic-ref", "--quiet", "HEAD")
	if err != nil || branch != BranchRef(before.Branch) {
		return errors.New("edit branch changed")
	}
	head, err := run("rev-parse", "HEAD")
	if err != nil || head != before.HeadSHA {
		return errors.New("edit head changed")
	}
	if _, err = run("diff", "--cached", "--quiet", "HEAD", "--"); err != nil {
		return errors.New("unexpected staged changes")
	}
	if len(files) == 0 || len(files) > 512 {
		return errors.New("invalid edit file count")
	}
	wanted := make(map[string]bool, len(files))
	for _, name := range files {
		if !fs.ValidPath(name) || name == "." || strings.TrimSpace(name) != name || strings.ContainsAny(name, "\\\r\n\x00") || !filepath.IsLocal(name) || wanted[name] {
			return errors.New("invalid edit path")
		}
		for _, part := range strings.Split(strings.ToLower(name), "/") {
			if part == ".git" || strings.HasPrefix(part, ".env") || part == ".ssh" || strings.HasSuffix(part, ".pem") || strings.HasSuffix(part, ".key") {
				return errors.New("protected edit path")
			}
		}
		if info, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) && (err != nil || !info.Mode().IsRegular()) {
			return errors.New("expected regular file or deletion")
		}
		wanted[name] = true
	}
	// Check the whole worktree before staging. Literal paths prevent pathspec expansion.
	paths, err := run("ls-files", "-z", "--modified", "--others", "--exclude-standard", "--deduplicate")
	if err != nil {
		return err
	}
	if err = matchEdits(paths, wanted); err != nil {
		return err
	}
	if _, err = run(append([]string{"--literal-pathspecs", "add", "--"}, files...)...); err != nil {
		return err
	}
	staged, err := run("diff", "--cached", "--no-renames", "--name-only", "-z", "HEAD", "--")
	if err != nil {
		return err
	}
	if err = matchEdits(staged, wanted); err != nil {
		return err
	}
	if _, err = run("diff", "--cached", "--check"); err != nil {
		return err
	}
	msg := fmt.Sprintf("Apply verified Codex edits on %s", before.Branch)
	if _, err = run("commit", "-m", msg, "-m", "Co-Authored-By: Codex <noreply@openai.com>"); err != nil {
		return err
	}
	_, err = checker.VerifyCheckout(ctx, dir, repo, before.Branch)
	return err
}

func matchEdits(raw string, wanted map[string]bool) error {
	names := strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00")
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if !wanted[name] || seen[name] {
			return errors.New("unexpected edit in worktree or index")
		}
		seen[name] = true
	}
	if len(seen) != len(wanted) {
		return errors.New("incomplete edit set")
	}
	return nil
}

func (m *WorktreeManager) checkEditDir(ctx context.Context, dir, private string) error {
	actual, err := m.gitIn(ctx, dir, "rev-parse", "--absolute-git-dir")
	if err != nil || !sameFile(actual, private) {
		return errors.New("edit checkout registration changed")
	}
	return nil
}

// releaseEditsLocked leaves dirty and unverifiable worktrees out of forced
// cleanup, including during shutdown. Resume has its own verified lease.
func (m *WorktreeManager) releaseEditsLocked(ctx context.Context, dir string) error {
	private, ok := m.editDirs[dir]
	if !ok {
		return nil
	}
	if err := m.checkEditDir(ctx, dir, private); err != nil {
		return fmt.Errorf("retained %q: %w", dir, err)
	}
	status, err := m.gitIn(ctx, dir, "status", "--porcelain", "--untracked-files=all")
	if err != nil || status != "" {
		return fmt.Errorf("retained Codex edits for manual recovery at %q", dir)
	}
	delete(m.editDirs, dir)
	return nil
}
