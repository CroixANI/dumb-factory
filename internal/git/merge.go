package git

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"

	"dumb-factory/internal/hostcmd"
)

type Runner func(ctx context.Context, workDir string, args ...string) (string, error)

type Checker struct {
	run           Runner
	acceptIgnored bool
}

func NewChecker(run Runner) Checker {
	if run == nil {
		run = hostcmd.Git
	}
	return Checker{run: run}
}

func (c Checker) AcceptingIgnoredFiles(accept bool) Checker {
	c.acceptIgnored = accept
	return c
}

func CheckMerge(ctx context.Context, workDir, headRef string) (MergeCheck, error) {
	return NewChecker(nil).CheckMerge(ctx, workDir, headRef)
}

func VerifyConflictResolution(ctx context.Context, workDir, oldHead, base, newHead string) error {
	return NewChecker(nil).VerifyConflictResolution(ctx, workDir, oldHead, base, newHead)
}

var shaRe = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

func IsCommitID(sha string) bool {
	return shaRe.MatchString(sha)
}

type MergeCheck struct {
	BaseSHA  string
	HeadSHA  string
	Conflict bool
}

var ErrMergeCheck = errors.New("merge check failed")

func (c Checker) CheckMerge(ctx context.Context, workDir, headRef string) (MergeCheck, error) {
	base, err := c.ResolveCommit(ctx, workDir, originMainRef)
	if err != nil {
		return MergeCheck{}, fmt.Errorf("%w: resolve origin/main: %w", ErrMergeCheck, err)
	}
	return c.CheckMergeAgainst(ctx, workDir, base, headRef)
}

func (c Checker) CheckMergeAgainst(ctx context.Context, workDir, base, headRef string) (MergeCheck, error) {
	if !IsCommitID(base) {
		return MergeCheck{}, fmt.Errorf("%w: invalid base commit id %q", ErrMergeCheck, base)
	}
	head, err := c.ResolveCommit(ctx, workDir, headRef)
	if err != nil {
		return MergeCheck{}, fmt.Errorf("%w: resolve %s: %w", ErrMergeCheck, headRef, err)
	}
	conflict, err := c.mergeTreeConflicts(ctx, workDir, base, head)
	if err != nil {
		return MergeCheck{}, err
	}
	return MergeCheck{BaseSHA: base, HeadSHA: head, Conflict: conflict}, nil
}

func (c Checker) mergeTreeConflicts(ctx context.Context, workDir, base, head string) (bool, error) {
	_, err := c.run(ctx, workDir, "merge-tree", "--write-tree", "--no-messages", "--name-only", base, head)
	if err == nil {
		return false, nil
	}
	if ctx.Err() != nil {
		return false, fmt.Errorf("%w: %w", ErrMergeCheck, ctx.Err())
	}
	if exitStatusOne(err) {
		return true, nil
	}
	return false, fmt.Errorf("%w: git merge-tree: %w", ErrMergeCheck, err)
}

func exitStatusOne(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 1
}

func (c Checker) ResolveCommit(ctx context.Context, workDir, rev string) (string, error) {
	out, err := c.run(ctx, workDir, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(out)
	if !IsCommitID(sha) {
		return "", fmt.Errorf("unexpected commit id %q for %s", sha, rev)
	}
	return sha, nil
}

func (c Checker) IsAncestor(ctx context.Context, workDir, ancestor, descendant string) (bool, error) {
	_, err := c.run(ctx, workDir, "merge-base", "--is-ancestor", ancestor, descendant)
	if err == nil {
		return true, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if exitStatusOne(err) {
		return false, nil
	}
	return false, fmt.Errorf("git merge-base --is-ancestor: %w", err)
}
