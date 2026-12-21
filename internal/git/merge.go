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

// Runner runs one git command in workDir and returns its standard output.
// hostcmd.Git is the bounded, cancellable production runner.
type Runner func(ctx context.Context, workDir string, args ...string) (string, error)

// Checker runs local git checks, and the two verified branch pushes in
// push.go, through an injected Runner. It
// holds no mutable state, so independent Checkers, and one Checker used by
// several goroutines, never share fakes or results.
type Checker struct {
	run Runner
}

// NewChecker returns a Checker that executes git commands with run, which
// must be safe for concurrent use when the Checker is. A nil run selects
// hostcmd.Git.
func NewChecker(run Runner) Checker {
	if run == nil {
		run = hostcmd.Git
	}
	return Checker{run: run}
}

// The functions below keep the package-level API on a production Checker so
// callers do not need to construct one.

// CheckMerge is Checker.CheckMerge on the production git runner.
func CheckMerge(ctx context.Context, workDir, headRef string) (MergeCheck, error) {
	return NewChecker(nil).CheckMerge(ctx, workDir, headRef)
}

// VerifyConflictResolution is Checker.VerifyConflictResolution on the
// production git runner.
func VerifyConflictResolution(ctx context.Context, workDir, oldHead, base, newHead string) error {
	return NewChecker(nil).VerifyConflictResolution(ctx, workDir, oldHead, base, newHead)
}

// shaRe matches a full SHA-1 or SHA-256 object name.
var shaRe = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// IsCommitID reports whether sha is a full, lower-case SHA-1 or SHA-256
// object name.
func IsCommitID(sha string) bool {
	return shaRe.MatchString(sha)
}

// MergeCheck is the result of a non-mutating three-way merge of one exact
// candidate commit with one exact base commit.
type MergeCheck struct {
	// BaseSHA is the origin/main commit the candidate was checked against.
	BaseSHA string
	// HeadSHA is the candidate commit.
	HeadSHA string
	// Conflict reports that merging HeadSHA into BaseSHA conflicts. A clean
	// result may still be behind BaseSHA; that alone is not a conflict.
	Conflict bool
}

// ErrMergeCheck marks a merge check that could not produce a result (a failed
// git command, missing ref or unsupported git version). It is never a
// conflict and must not trigger a repair.
var ErrMergeCheck = errors.New("merge check failed")

// CheckMerge resolves origin/main and headRef in workDir to commits and runs
// git merge-tree --write-tree on that exact pair without touching the index,
// the working tree or any ref. Callers with a verified base commit from
// RefreshMain use CheckMergeAgainst. Failures wrap ErrMergeCheck and are
// distinct from conflicts.
func (c Checker) CheckMerge(ctx context.Context, workDir, headRef string) (MergeCheck, error) {
	base, err := c.ResolveCommit(ctx, workDir, originMainRef)
	if err != nil {
		return MergeCheck{}, fmt.Errorf("%w: resolve origin/main: %w", ErrMergeCheck, err)
	}
	return c.CheckMergeAgainst(ctx, workDir, base, headRef)
}

// CheckMergeAgainst checks headRef against the supplied full base commit ID.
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

// mergeTreeConflicts runs git merge-tree --write-tree for base and head and
// reports whether the merge conflicts. Exit status 1 means conflicts; any
// other failure wraps ErrMergeCheck.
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

// exitStatusOne reports whether err is a git exit status of 1, the "conflicts"
// result of merge-tree and the "not an ancestor" result of merge-base.
func exitStatusOne(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 1
}

// ResolveCommit returns the full commit id of rev in workDir.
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

// IsAncestor reports whether ancestor is reachable from descendant.
func (c Checker) IsAncestor(ctx context.Context, workDir, ancestor, descendant string) (bool, error) {
	_, err := c.run(ctx, workDir, "merge-base", "--is-ancestor", ancestor, descendant)
	if err == nil {
		return true, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if exitStatusOne(err) { // exit status 1: not an ancestor
		return false, nil
	}
	return false, fmt.Errorf("git merge-base --is-ancestor: %w", err)
}
