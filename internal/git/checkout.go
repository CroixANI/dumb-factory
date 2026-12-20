package git

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"dumb-factory/internal/hostcmd"
)

// VerifiedCheckout is the branch and commit actually checked out in a worktree
// after host-side verification. Publication and fixes use it instead of the
// branch reported by the coder.
type VerifiedCheckout struct {
	// Branch is the short name of the checked-out local branch.
	Branch string
	// HeadSHA is the full object name of the checked-out commit.
	HeadSHA string
}

// VerifyRepository is Checker.VerifyRepository on the production git runner.
func VerifyRepository(ctx context.Context, dir, repo string) (string, error) {
	return NewChecker(nil).VerifyRepository(ctx, dir, repo)
}

// VerifyCheckout is Checker.VerifyCheckout on the production git runner.
func VerifyCheckout(ctx context.Context, workDir, repo, wantBranch string) (VerifiedCheckout, error) {
	return NewChecker(nil).VerifyCheckout(ctx, workDir, repo, wantBranch)
}

// VerifyRepairCheckout is Checker.VerifyRepairCheckout on the production git
// runner.
func VerifyRepairCheckout(ctx context.Context, workDir, repo, wantBranch, oldHead string) error {
	return NewChecker(nil).VerifyRepairCheckout(ctx, workDir, repo, wantBranch, oldHead)
}

// VerifyRepository resolves the Git worktree root from dir (the current
// directory when empty) and verifies its origin without making network calls
// or imposing the branch and cleanliness constraints of publication.
func (c Checker) VerifyRepository(ctx context.Context, dir, repo string) (string, error) {
	if _, err := splitRepo(repo); err != nil {
		return "", err
	}
	ctx = hostcmd.IsolateProcessGroup(ctx)
	root, err := c.run(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", repositoryReadError("resolve Git worktree root", err)
	}
	if !filepath.IsAbs(root) {
		return "", errors.New("missing absolute worktree root from git")
	}
	if err := c.verifyOrigin(ctx, root, repo); err != nil {
		return "", err
	}
	return root, nil
}

// VerifyCheckout verifies that workDir has a clean, attached, non-protected
// local branch whose origin points at repo, and that it equals wantBranch when
// wantBranch is non-empty. It returns the actual branch and HEAD commit.
func (c Checker) VerifyCheckout(ctx context.Context, workDir, repo, wantBranch string) (VerifiedCheckout, error) {
	want := strings.TrimSpace(wantBranch)
	if want != "" {
		if err := ValidateBranchName(want); err != nil {
			return VerifiedCheckout{}, fmt.Errorf("refusing reported branch: %w", err)
		}
	}
	if _, err := splitRepo(repo); err != nil {
		return VerifiedCheckout{}, err
	}

	ref, err := c.run(ctx, workDir, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return VerifiedCheckout{}, fmt.Errorf("refusing detached HEAD: %w", err)
	}
	actual, ok := strings.CutPrefix(strings.TrimSpace(ref), "refs/heads/")
	if !ok {
		return VerifiedCheckout{}, fmt.Errorf("refusing checkout of non-branch ref %q", ref)
	}
	if err := ValidateBranchName(actual); err != nil {
		return VerifiedCheckout{}, fmt.Errorf("refusing checked-out branch: %w", err)
	}
	if want != "" && want != actual {
		return VerifiedCheckout{}, fmt.Errorf("reported branch %q does not match checked-out branch %q", want, actual)
	}

	dirty, err := c.run(ctx, workDir, "status", "--porcelain")
	if err != nil {
		return VerifiedCheckout{}, fmt.Errorf("check git status: %w", err)
	}
	if dirty != "" {
		return VerifiedCheckout{}, fmt.Errorf("working tree has uncommitted changes on branch %q", actual)
	}

	sha, err := c.run(ctx, workDir, "rev-parse", "--verify", "--end-of-options", BranchRef(actual)+"^{commit}")
	if err != nil {
		return VerifiedCheckout{}, fmt.Errorf("resolve HEAD of %q: %w", actual, err)
	}
	sha = strings.TrimSpace(sha)
	if !IsCommitID(sha) {
		return VerifiedCheckout{}, fmt.Errorf("unexpected commit id %q for branch %q", sha, actual)
	}

	if err := c.verifyOrigin(ctx, workDir, repo); err != nil {
		return VerifiedCheckout{}, err
	}
	return VerifiedCheckout{Branch: actual, HeadSHA: sha}, nil
}

// VerifyRepairCheckout verifies that an interrupted conflict repair in workDir
// may continue: HEAD is attached to wantBranch, origin points at repo and the
// branch tip is oldHead or a descendant of it (the coder may already have
// committed the merge). Unlike VerifyCheckout it tolerates uncommitted edits
// and a merge in progress, which a repair interrupted by a provider quota
// leaves behind on purpose. It performs no writes.
func (c Checker) VerifyRepairCheckout(ctx context.Context, workDir, repo, wantBranch, oldHead string) error {
	want := strings.TrimSpace(wantBranch)
	if err := ValidateBranchName(want); err != nil {
		return fmt.Errorf("refusing repair branch: %w", err)
	}
	if _, err := splitRepo(repo); err != nil {
		return err
	}
	if !IsCommitID(oldHead) {
		return fmt.Errorf("verify repair checkout: invalid commit id %q", oldHead)
	}
	ref, err := c.run(ctx, workDir, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return fmt.Errorf("refusing detached HEAD: %w", err)
	}
	if actual, ok := strings.CutPrefix(strings.TrimSpace(ref), "refs/heads/"); !ok || actual != want {
		return fmt.Errorf("checked-out ref %q is not repair branch %q", strings.TrimSpace(ref), want)
	}
	tip, err := c.ResolveCommit(ctx, workDir, BranchRef(want))
	if err != nil {
		return fmt.Errorf("resolve tip of %q: %w", want, err)
	}
	if tip != oldHead {
		ok, err := c.IsAncestor(ctx, workDir, oldHead, tip)
		if err != nil {
			return fmt.Errorf("verify repair checkout: %w", err)
		}
		if !ok {
			return fmt.Errorf("branch %q moved from %s to %s, which does not contain it", want, oldHead, tip)
		}
	}
	return c.verifyOrigin(ctx, workDir, repo)
}

// verifyOrigin checks that every fetch and push URL of the origin remote
// identifies repo on github.com.
func (c Checker) verifyOrigin(ctx context.Context, workDir, repo string) error {
	for _, push := range []bool{false, true} {
		kind := "fetch"
		args := []string{"remote", "get-url"}
		if push {
			kind = "push"
			args = append(args, "--push")
		}
		raw, err := c.run(ctx, workDir, append(args, "--all", "origin")...)
		if err != nil {
			return repositoryReadError("read origin "+kind+" URLs", err)
		}
		if strings.TrimSpace(raw) == "" {
			return fmt.Errorf("origin has no %s URL", kind)
		}
		for _, line := range strings.Split(raw, "\n") {
			got, err := ParseGitHubRemote(line)
			if err != nil {
				return fmt.Errorf("origin %s URL must identify a repository on github.com", kind)
			}
			if !strings.EqualFold(got, repo) {
				return fmt.Errorf("origin %s URL does not match configured repository %s", kind, repo)
			}
		}
	}
	return ctx.Err()
}

// Git errors can contain config values and remote URLs, including credentials.
// Preserve cancellation and timeout without including the command's stderr.
func repositoryReadError(action string, err error) error {
	if errors.Is(err, hostcmd.ErrTimeout) {
		return fmt.Errorf("%s: %w: %w", action, hostcmd.ErrTimeout, context.DeadlineExceeded)
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, cause) {
			return fmt.Errorf("%s: %w", action, cause)
		}
	}
	return fmt.Errorf("could not %s", action)
}
