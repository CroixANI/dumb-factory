package git

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
)

// PushBranch is Checker.PushBranch on the production git runner.
func PushBranch(ctx context.Context, repo, workDir, branch, expectedHead string, logger *slog.Logger) (string, error) {
	return NewChecker(nil).PushBranch(ctx, repo, workDir, branch, expectedHead, logger)
}

// PushNewBranch publishes a branch the coder committed locally and that does
// not exist on origin yet. It is the initial push of the delivery publisher.
// wantBranch may be empty, in which case the checked-out branch is used;
// otherwise it must match the checkout. The checkout is verified first
// (VerifyCheckout: repo, clean tree, attached non-protected branch, origin
// identity). If expectedHead is set (compared without regard to case) the
// verified head must equal it. The branch must be strictly ahead of
// origin/main: a failing or unparsable count, or fewer than one commit,
// refuses the push. The
// verified commit is then pushed without force, pinned in an explicit
// refspec, and tracking is set up on a best-effort basis. A push that reports
// an error is reconciled once (see pushPinned). A nil logger selects
// slog.Default().
//
// It returns the verified checkout, whose HeadSHA is the commit that was
// pushed.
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
	// Git push -u only sets tracking for a local branch source. The pinned
	// commit push updates the tracking ref, so associate the branch afterwards.
	if _, err := c.run(ctx, workDir, "branch", "--set-upstream-to=refs/remotes/origin/"+branch, branch); err != nil {
		logger.Warn("could not set upstream for published branch", "branch", branch, "err", err)
	}
	return checkout, nil
}

// PushBranch pushes new commits on an existing feature branch (for example,
// review fixes committed by the coder) to origin. branch is required: it must
// be the branch actually checked out in workDir, and origin must identify
// repo. It refuses protected, detached, invalid or mismatched branches, a
// dirty working tree and branches with no commits ahead of origin/<branch>.
// If the ahead count command itself fails (origin/<branch> may be unknown
// locally) the push is still attempted and git decides; a count that is
// unparsable or below one refuses it. If expectedHead is set, the checkout
// must match it. The returned SHA is the verified commit sent in the explicit
// refspec. A push that reports an error is reconciled once (see pushPinned).
// A nil logger selects slog.Default().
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
		// origin/<branch> may be unknown locally; let git push decide.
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

// pushPinned is the single push command: it sends the already verified
// commit headSHA to origin's branch without force. It is deliberately
// unexported so every push goes through a verifying path above.
//
// A failed push may still have been applied (the response was lost after the
// remote accepted the update). The push is never repeated; instead, while ctx
// is live, the origin identity is verified again and one bounded
// "git ls-remote --refs" reads the exact branch ref from the remote itself,
// never from local tracking refs. Only a unique, exact, valid listing of
// headSHA confirms the push. In every other case, including cancellation at
// any boundary, the original push error is returned unchanged. Neither that
// error nor the remote's output is logged, because both can carry URLs.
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

// pushLanded reports whether origin itself lists branch at exactly headSHA.
// Any doubt (canceled caller, changed or unreadable origin, failed or
// unparsable read, missing, moved or ambiguous ref) is "no".
func (c Checker) pushLanded(ctx context.Context, workDir, repo, headSHA, branch string) bool {
	if ctx.Err() != nil || !IsCommitID(headSHA) {
		return false
	}
	// Every fetch and push URL must still identify the configured
	// repository; ls-remote reads the fetch URL and push writes to the push
	// URLs, so all of them have to agree before the read means anything.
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

// listsExactlyOnce parses "git ls-remote" output and reports whether ref
// appears exactly once, at sha. ls-remote matches patterns against the tail
// of a ref name, so other well-formed lines (for example refs/heads/x/<ref>)
// are ignored, but any malformed line makes the whole listing untrustworthy.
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

// pushRefspec uses a commit expression so Git cannot resolve the source as a
// ref named after the SHA. The destination is updated without force.
func pushRefspec(headSHA, branch string) string {
	return headSHA + "^{commit}:" + BranchRef(branch)
}
