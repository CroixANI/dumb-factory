package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"dumb-factory/internal/runner"
)

var errPRWriteBlocked = errors.New("published PR is not eligible for automated writes")

// publishedPR is the identity and stage owned by the current worker. Only
// recovered Ready PRs depend on the presence of factory attribution.
type publishedPR struct {
	repo, url, branch string
	draft, attributed bool
}

func (p publishedPR) admit(s runner.PRSnapshot, head string) error {
	repo, number, err := runner.ParsePRURL(p.url)
	if err != nil || !strings.EqualFold(repo, p.repo) ||
		!s.URLVerified || s.Number != number || !matchesPRURL(p.repo, number, s.URL) {
		return fmt.Errorf("%w: PR identity unverified", errPRWriteBlocked)
	}
	if s.IsMerged() {
		return &runner.PRNotOpenError{URL: p.url, State: "MERGED"}
	}
	if s.IsClosed() {
		return &runner.PRNotOpenError{URL: p.url, State: "CLOSED"}
	}
	if !strings.EqualFold(s.State, "OPEN") || !s.SameRepo || s.BaseRefName != "main" ||
		runner.ValidateBranchName(p.branch) != nil || s.HeadRefName != p.branch ||
		!runner.IsFullCommitSHA(s.HeadSHA) || !runner.IsFullCommitSHA(head) {
		return fmt.Errorf("%w: source, base or head unverified", errPRWriteBlocked)
	}
	if !s.DraftKnown || s.IsDraft != p.draft {
		return fmt.Errorf("%w: expected Draft status %t", errPRWriteBlocked, p.draft)
	}
	if !s.LabelsComplete || automationHeld(s) {
		return fmt.Errorf("%w: labels incomplete or automation held", errPRWriteBlocked)
	}
	for _, name := range s.Labels {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("%w: unnamed label", errPRWriteBlocked)
		}
	}
	if !archiveBranchMatchesMilestone(s.HeadRefName, s.MilestoneNumber) {
		return fmt.Errorf("%w: archive branch and milestone do not match", errPRWriteBlocked)
	}
	if p.attributed {
		if _, ok := idleRepairLabels(s.Labels); !ok {
			return fmt.Errorf("%w: factory attribution missing", errPRWriteBlocked)
		}
	}
	if !strings.EqualFold(s.HeadSHA, head) {
		// All other evidence must pass before a changed head can trigger
		// a human handoff or a retry for the previous published head.
		return &runner.HeadMismatchError{URL: p.url, Published: s.HeadSHA, Local: head}
	}
	return nil
}

// readPRSnapshot honors cancellation even if the snapshot reader succeeds.
func readPRSnapshot(ctx context.Context, p publishedPR, read func(context.Context, string, string) (runner.PRSnapshot, error)) (runner.PRSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return runner.PRSnapshot{}, err
	}
	s, err := read(ctx, p.repo, p.url)
	if ctx.Err() != nil {
		return runner.PRSnapshot{}, ctx.Err()
	}
	return s, err
}
