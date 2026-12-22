package git

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
)

func PushBranch(ctx context.Context, repo, workDir, branch, expectedHead string, logger *slog.Logger) (string, error) {
	return NewChecker(nil).PushBranch(ctx, repo, workDir, branch, expectedHead, logger)
}

func (c Checker) PushNewBranch(ctx context.Context, repo, workDir, wantBranch, expectedHead string, logger *slog.Logger) (VerifiedCheckout, error) {
	if logger == nil {
		logger = slog.Default()
	}
	checkout, err := c.VerifyCheckout(ctx, workDir, repo, wantBranch)
	if err != nil {
		return VerifiedCheckout{}, fmt.Errorf("refusing to publish: %w", err)
	}
	branch := checkout.Branch
	head := checkout.HeadSHA
	if expectedHead != "" && !strings.EqualFold(head, expectedHead) {
		return VerifiedCheckout{}, fmt.Errorf("refusing to publish %q: expected head %s, found %s", branch, expectedHead, head)
	}

	aheadRaw, err := c.run(ctx, workDir, "rev-list", "--count", "refs/remotes/origin/main.."+head)
	if err != nil {
		return VerifiedCheckout{}, fmt.Errorf("check commits ahead of origin/main on %q: %w", branch, err)
	}
	ahead, err := strconv.Atoi(strings.TrimSpace(aheadRaw))
	if err != nil || ahead < 1 {
		return VerifiedCheckout{}, fmt.Errorf("branch %q has no commits ahead of origin/main", branch)
	}

	logger.Info("pushing branch from host", "branch", branch, "head", head, "commits_ahead", ahead)
	if err := c.pushPinned(ctx, workDir, repo, head, branch, logger); err != nil {
		return VerifiedCheckout{}, err
	}
	if _, err := c.run(ctx, workDir, "branch", "--set-upstream-to=refs/remotes/origin/"+branch, branch); err != nil {
		logger.Warn("could not set upstream for published branch", "branch", branch, "err", err)
	}
	return checkout, nil
}

func (c Checker) PushBranch(ctx context.Context, repo, workDir, branch, expectedHead string, logger *slog.Logger) (string, error) {
	if logger == nil {
		logger = slog.Default()
	}
	branch = strings.TrimSpace(branch)
	if err := ValidateBranchName(branch); err != nil {
		return "", fmt.Errorf("refusing to push: %w", err)
	}
	checkout, err := c.VerifyCheckout(ctx, workDir, repo, branch)
	if err != nil {
		return "", fmt.Errorf("refusing to push: %w", err)
	}
	head := checkout.HeadSHA
	if expectedHead != "" && !strings.EqualFold(head, expectedHead) {
		return "", fmt.Errorf("refusing to push %q: expected head %s, found %s", branch, expectedHead, head)
	}

	aheadRaw, err := c.run(ctx, workDir, "rev-list", "--count", "refs/remotes/origin/"+branch+".."+head)
	if err != nil {
		logger.Debug("could not count commits ahead of remote branch; pushing anyway",
			"branch", branch, "err", err)
	} else if ahead, convErr := strconv.Atoi(strings.TrimSpace(aheadRaw)); convErr != nil || ahead < 1 {
		return "", fmt.Errorf("branch %q has no new commits ahead of origin/%s", branch, branch)
	}

	logger.Info("pushing branch updates from host", "branch", branch, "head", head)
	if err := c.pushPinned(ctx, workDir, repo, head, branch, logger); err != nil {
		return "", err
	}
	return head, nil
}

func (c Checker) pushPinned(ctx context.Context, workDir, repo, headSHA, branch string, logger *slog.Logger) error {
	_, err := c.run(ctx, workDir, "push", "origin", pushRefspec(headSHA, branch))
	if err == nil {
		return nil
	}
	pushErr := fmt.Errorf("git push origin %s: %w", branch, err)
	if c.pushLanded(ctx, workDir, repo, headSHA, branch) {
		logger.Warn("git push reported an error, but origin confirms the branch is at the pushed commit; not pushing again",
			"branch", branch, "head", headSHA)
		return nil
	}
	return pushErr
}

func (c Checker) pushLanded(ctx context.Context, workDir, repo, headSHA, branch string) bool {
	if ctx.Err() != nil || !IsCommitID(headSHA) {
		return false
	}
	if err := c.verifyOrigin(ctx, workDir, repo); err != nil {
		return false
	}
	ref := BranchRef(branch)
	out, err := c.run(ctx, workDir, "ls-remote", "--refs", "origin", ref)
	if err != nil || ctx.Err() != nil {
		return false
	}
	return listsExactlyOnce(out, ref, headSHA)
}

func listsExactlyOnce(out, ref, sha string) bool {
	matches := 0
	for _, line := range strings.Split(out, "\n") {
		gotSHA, gotRef, ok := strings.Cut(line, "\t")
		if !ok || !IsCommitID(gotSHA) || gotRef == "" || strings.ContainsAny(gotRef, "\t\r") {
			return false
		}
		if gotRef != ref {
			continue
		}
		if gotSHA != sha {
			return false
		}
		matches++
	}
	return matches == 1
}

func pushRefspec(headSHA, branch string) string {
	return headSHA + "^{commit}:" + BranchRef(branch)
}
