package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
)

var errPRWriteBlocked = errors.New("published PR is not eligible for automated writes")

var errPRUnread = fmt.Errorf("%w: published PR could not be read", errPRWriteBlocked)

var errCheckoutUnverified = fmt.Errorf("%w: local checkout could not be verified", errPRWriteBlocked)

func unreadPR(err error) bool {
	var moved *github.HeadMismatchError
	var ended *github.PRNotOpenError
	return !errors.As(err, &moved) && !errors.As(err, &ended) && !errors.Is(err, errPRWriteBlocked) &&
		!errors.Is(err, github.ErrUnverifiedClaim) && !errors.Is(err, github.ErrApprovalRefused)
}

type publishedPR struct {
	repo, url, branch string
	draft             bool
	reviewedBase      string
	recoveredLabels   map[string]struct{}
	previousHead      string
}

func (p publishedPR) reportsPreviousHead(s github.PRSnapshot, head string) bool {
	return p.previousHead != "" && strings.EqualFold(s.HeadSHA, p.previousHead) && !strings.EqualFold(head, p.previousHead)
}

func (p publishedPR) verifyIdentity(s github.PRSnapshot) error {
	repo, number, err := github.ParsePRURL(p.url)
	if err != nil || !strings.EqualFold(repo, p.repo) ||
		!s.URLVerified || s.Number != number || !matchesIdlePR(p.repo, number, s.URL) {
		return fmt.Errorf("%w: PR identity unverified", errPRWriteBlocked)
	}
	return nil
}

func (p publishedPR) admit(s github.PRSnapshot, head string) error {
	if err := p.verifyIdentity(s); err != nil {
		return err
	}
	if s.IsMerged() {
		return &github.PRNotOpenError{URL: p.url, State: "MERGED"}
	}
	if s.IsClosed() {
		return &github.PRNotOpenError{URL: p.url, State: "CLOSED"}
	}
	if !strings.EqualFold(s.State, "OPEN") || !s.SameRepo || s.BaseRefName != "main" ||
		git.ValidateBranchName(p.branch) != nil || s.HeadRefName != p.branch ||
		!git.IsFullCommitSHA(s.HeadSHA) || !git.IsFullCommitSHA(head) {
		return fmt.Errorf("%w: source, base or head unverified", errPRWriteBlocked)
	}
	if p.reviewedBase != "" && s.BaseSHA != p.reviewedBase {
		return fmt.Errorf("%w: reviewed base changed", errPRWriteBlocked)
	}
	if !s.DraftKnown || (s.IsDraft != p.draft && !p.reportsPreviousHead(s, head)) {
		return fmt.Errorf("%w: expected Draft status %t", errPRWriteBlocked, p.draft)
	}
	if !s.LabelsComplete || AutomationHeld(s) {
		return fmt.Errorf("%w: labels incomplete or automation held", errPRWriteBlocked)
	}
	for _, name := range s.Labels {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("%w: unnamed label", errPRWriteBlocked)
		}
	}
	if !automationAdmitsBranch(s.HeadRefName, s.MilestoneNumber) {
		return fmt.Errorf("%w: archive branch does not admit automated writes", errPRWriteBlocked)
	}
	if p.recoveredLabels != nil {
		labels, attributed := idleRepairLabels(s.Labels)
		if !attributed || !maps.Equal(labels, p.recoveredLabels) {
			return fmt.Errorf("%w: recovered PR labels changed", errPRWriteBlocked)
		}
	}
	if !strings.EqualFold(s.HeadSHA, head) {
		return &github.HeadMismatchError{URL: p.url, Published: s.HeadSHA, Local: head}
	}
	return nil
}

func (p publishedPR) escalationCheck(read func(context.Context, string, string) (github.PRSnapshot, error), head string, allowExternal bool) func(context.Context) error {
	pinned := ""
	return func(ctx context.Context) error {
		snap, err := readPRSnapshot(ctx, p, read)
		if err != nil {
			return err
		}
		if head != "" && p.reportsPreviousHead(snap, head) {
			snap.HeadSHA = head
		}
		want, tolerate := head, allowExternal
		if pinned != "" {
			want, tolerate = pinned, false
		}
		if want == "" {
			want = snap.HeadSHA
		}
		err = p.admit(snap, want)
		var mismatch *github.HeadMismatchError
		if tolerate && errors.As(err, &mismatch) {
			err = nil
		}
		if err == nil && pinned == "" {
			pinned = snap.HeadSHA
		}
		return err
	}
}

func (s *prRepairState) isFactoryHead(head string) bool {
	return s.isPreviousHead(head) || s.isExpectedHead(head)
}

func reportSnapshot(read func(context.Context, string, string) (github.PRSnapshot, error), state *prRepairState,
	listedHead func(context.Context, github.PRSnapshot) (string, error),
) func(context.Context, string, string) (github.PRSnapshot, error) {
	return func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
		s, err := read(ctx, repo, url)
		if err != nil {
			return s, err
		}
		listed, err := listedHead(ctx, s)
		if err != nil || strings.EqualFold(listed, s.HeadSHA) || state.isFactoryHead(listed) {
			return s, err
		}
		if !state.isFactoryHead(s.HeadSHA) {
			return s, &github.HeadMismatchError{URL: s.URL, Published: listed, Local: s.HeadSHA}
		}
		s.HeadSHA = listed
		return s, nil
	}
}

func readPRSnapshot(ctx context.Context, p publishedPR, read func(context.Context, string, string) (github.PRSnapshot, error)) (github.PRSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return github.PRSnapshot{}, err
	}
	s, err := read(ctx, p.repo, p.url)
	if ctx.Err() != nil {
		return github.PRSnapshot{}, ctx.Err()
	}
	if err == nil && s.IsMerged() && p.verifyIdentity(s) == nil {
		traceFrom(ctx).observeMerge(s)
	}
	return s, err
}
