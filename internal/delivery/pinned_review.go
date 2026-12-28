package delivery

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/prompts"
)

const (
	maxReviewPathBytes = 8 << 10
	maxReviewPaths     = 64
	reviewGitTimeout   = 30 * time.Second
)

func readReviewGit(ctx context.Context, dir string, stdout io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "--literal-pathspecs", "--no-optional-locks", "-c", "core.fsmonitor=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
	cmd.Stdout = stdout
	cmd.WaitDelay = 2 * time.Second
	return hostcmd.NewProcessTree(cmd).Run()
}

func pinnedReviewGitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	var out reviewEvidence
	if err := readReviewGit(ctx, dir, &out, args...); err != nil {
		return "", fmt.Errorf("read pinned review Git output: %w", err)
	}
	return strings.TrimSpace(out.String()), nil
}

func verifyPinnedReviewCheckout(ctx context.Context, dir, branch, head string) error {
	ctx, cancel := context.WithTimeout(ctx, reviewGitTimeout)
	defer cancel()
	ref, err := pinnedReviewGitOutput(ctx, dir, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return err
	}
	if ref != git.BranchRef(branch) {
		return errors.New("review checkout does not match the assigned branch")
	}
	status, err := pinnedReviewGitOutput(ctx, dir, "status", "--porcelain=v1", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return err
	}
	if status != "" {
		return errors.New("review checkout has uncommitted changes")
	}
	actual, err := git.NewChecker(pinnedReviewGitOutput).ResolveCommit(ctx, dir, "HEAD")
	if err != nil {
		return err
	}
	if actual != head {
		return errors.New("review checkout does not match the assigned head")
	}
	return ctx.Err()
}

func (a reviewAssignment) preparePinnedReview(ctx context.Context, prompt string) (preparedReview, error) {
	ctx, cancel := context.WithTimeout(ctx, reviewGitTimeout)
	defer cancel()
	if !git.IsFullCommitSHA(a.head) || a.branch == "" || a.workDir == "" {
		return preparedReview{}, errors.New("missing pinned review checkout identity")
	}
	head := strings.ToLower(a.head)
	if err := verifyPinnedReviewCheckout(ctx, a.workDir, a.branch, head); err != nil {
		return preparedReview{}, err
	}
	base, err := git.NewChecker(pinnedReviewGitOutput).ResolveCommit(ctx, a.workDir, reviewBaseRef)
	if err != nil {
		return preparedReview{}, err
	}
	mergeBase, err := pinnedReviewGitOutput(ctx, a.workDir, "merge-base", "--all", base, head)
	if err != nil {
		return preparedReview{}, err
	}
	if !git.IsCommitID(mergeBase) {
		return preparedReview{}, errors.New("missing unique review merge base")
	}
	count, err := pinnedReviewGitOutput(ctx, a.workDir, "rev-list", "--count", base+".."+head, "--")
	if err != nil {
		return preparedReview{}, err
	}
	commits, err := strconv.Atoi(count)
	if err != nil || commits < 0 {
		return preparedReview{}, errors.New("invalid review commit count")
	}
	assignment := prompts.PinnedReview{Prompt: prompt, Base: base, Head: head, MergeBase: mergeBase, Commits: commits}
	var output reviewPathOutput
	if err := readReviewGit(ctx, a.workDir, &output, "diff", "--name-status", "-z", "--no-color", "--no-ext-diff", "--no-textconv", "--no-relative", "--ignore-submodules=none", "--find-renames=50%", mergeBase, head, "--"); err != nil {
		return preparedReview{}, fmt.Errorf("collect pinned review paths: %w", err)
	}
	assignment.Changes, assignment.Incomplete, err = reviewPaths(output.data.String(), output.overflow)
	if err != nil {
		return preparedReview{}, err
	}
	return preparedReview{prompt: assignment.Render(), head: head}, ctx.Err()
}

type reviewPathOutput struct {
	data     strings.Builder
	overflow bool
}

func (b *reviewPathOutput) Write(p []byte) (int, error) {
	n := min(len(p), maxReviewPathBytes-b.data.Len())
	b.overflow = b.overflow || n < len(p)
	b.data.Write(p[:n])
	return len(p), nil
}

func reviewPaths(raw string, overflow bool) ([]prompts.ReviewPath, bool, error) {
	var paths []prompts.ReviewPath
	size := 0
	for raw != "" {
		status, rest, ok := strings.Cut(raw, "\x00")
		if !ok && overflow {
			break
		}
		if !validReviewPathStatus(status) {
			return nil, false, errors.New("invalid pinned review path status")
		}
		path, rest, ok := strings.Cut(rest, "\x00")
		var destination string
		if ok && (status[0] == 'R' || status[0] == 'C') {
			destination, rest, ok = strings.Cut(rest, "\x00")
			if ok && destination == "" {
				return nil, false, errors.New("empty destination in pinned review paths")
			}
		}
		if !ok && overflow {
			break
		}
		if !ok || path == "" {
			return nil, false, errors.New("invalid pinned review paths")
		}
		entry := prompts.ReviewPath{Status: status, Path: strconv.QuoteToASCII(path)}
		if destination != "" {
			entry.Destination = strconv.QuoteToASCII(destination)
		}
		size += len(entry.Status) + len(entry.Path) + len("     \n")
		if entry.Destination != "" {
			size += 1 + len(entry.Destination)
		}
		if len(paths) == maxReviewPaths || size > maxReviewPathBytes {
			return paths, true, nil
		}
		paths = append(paths, entry)
		raw = rest
	}
	return paths, overflow, nil
}

func validReviewPathStatus(status string) bool {
	if len(status) == 1 {
		return strings.Contains("ADMTUXB", status)
	}
	if len(status) < 2 || len(status) > 4 || !strings.ContainsRune("RCM", rune(status[0])) {
		return false
	}
	score, err := strconv.ParseUint(status[1:], 10, 8)
	return err == nil && score <= 100
}
