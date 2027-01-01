package git

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/repoid"
)

type VerifiedCheckout struct {
	Branch  string
	HeadSHA string
}

func VerifyRepository(ctx context.Context, dir, repo string) (string, error) {
	return NewChecker(nil).VerifyRepository(ctx, dir, repo)
}

func VerifyCheckout(ctx context.Context, workDir, repo, wantBranch string) (VerifiedCheckout, error) {
	return NewChecker(nil).VerifyCheckout(ctx, workDir, repo, wantBranch)
}

func VerifyRepairCheckout(ctx context.Context, workDir, repo, wantBranch, oldHead string) error {
	return NewChecker(nil).VerifyRepairCheckout(ctx, workDir, repo, wantBranch, oldHead)
}

func (c Checker) VerifyRepository(ctx context.Context, dir, repo string) (string, error) {
	if _, _, err := repoid.ParsePath(repo); err != nil {
		return "", err
	}
	root, err := c.worktreeRoot(ctx, dir)
	if err != nil {
		return "", err
	}
	if err := c.verifyOrigin(ctx, root, repo); err != nil {
		return "", err
	}
	return root, nil
}

func (c Checker) worktreeRoot(ctx context.Context, dir string) (string, error) {
	root, err := c.run(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", repositoryReadError("resolve Git worktree root", err)
	}
	if !filepath.IsAbs(root) {
		return "", errors.New("missing absolute worktree root from git")
	}
	return root, nil
}

func (c Checker) VerifyCheckout(ctx context.Context, workDir, repo, wantBranch string) (VerifiedCheckout, error) {
	want := strings.TrimSpace(wantBranch)
	if want != "" {
		if err := ValidateBranchName(want); err != nil {
			return VerifiedCheckout{}, fmt.Errorf("refusing reported branch: %w", err)
		}
	}
	if _, _, err := repoid.ParsePath(repo); err != nil {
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

func (c Checker) VerifyRepairCheckout(ctx context.Context, workDir, repo, wantBranch, oldHead string) error {
	want := strings.TrimSpace(wantBranch)
	if err := ValidateBranchName(want); err != nil {
		return fmt.Errorf("refusing repair branch: %w", err)
	}
	if _, _, err := repoid.ParsePath(repo); err != nil {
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

func OriginRepository(ctx context.Context, dir string) (string, error) {
	return NewChecker(nil).OriginRepository(ctx, dir)
}

func (c Checker) OriginRepository(ctx context.Context, dir string) (string, error) {
	root, err := c.worktreeRoot(ctx, dir)
	if err != nil {
		return "", err
	}
	var repo string
	err = c.eachOriginURL(ctx, root, func(_, got string) error {
		if repo != "" && !strings.EqualFold(got, repo) {
			return fmt.Errorf("origin names both %s and %s", repo, got)
		}
		repo = got
		return nil
	})
	if err != nil {
		return "", err
	}
	return repo, nil
}

func (c Checker) verifyOrigin(ctx context.Context, workDir, repo string) error {
	return c.eachOriginURL(ctx, workDir, func(kind, got string) error {
		if !strings.EqualFold(got, repo) {
			return fmt.Errorf("origin %s URL does not match configured repository %s", kind, repo)
		}
		return nil
	})
}

func (c Checker) eachOriginURL(ctx context.Context, workDir string, visit func(kind, repo string) error) error {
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
			if err := visit(kind, got); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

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
