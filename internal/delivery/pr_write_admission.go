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

// publishedPR is the identity and stage owned by the current worker.
// Recovered PRs also pin the complete label set that proved attribution.
type publishedPR struct {
	repo, url, branch string
	draft             bool
	reviewedBase      string // populated for writes bound to an ACP verdict
	recoveredLabels   map[string]struct{}
}

func (p publishedPR) admit(s github.PRSnapshot, head string) error {
	repo, number, err := github.ParsePRURL(p.url)
	if err != nil || !strings.EqualFold(repo, p.repo) ||
		!s.URLVerified || s.Number != number || !matchesIdlePR(p.repo, number, s.URL) {
		return fmt.Errorf("%w: PR identity unverified", errPRWriteBlocked)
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
	if !idleArchiveMatchesMilestone(s.HeadRefName, s.MilestoneNumber) {
		return fmt.Errorf("%w: archive branch and milestone do not match", errPRWriteBlocked)
	}
	if p.recoveredLabels != nil {
		labels, attributed := idleRepairLabels(s.Labels)
		if !attributed || !maps.Equal(labels, p.recoveredLabels) {
			return fmt.Errorf("%w: recovered PR labels changed", errPRWriteBlocked)
		}
	}
	if !strings.EqualFold(s.HeadSHA, head) {
		// All other evidence must pass before a changed head can trigger
		// a human handoff or a retry for the previous published head.
		return &github.HeadMismatchError{URL: p.url, Published: s.HeadSHA, Local: head}
	}
	return nil
}

// escalationCheck returns a check that rereads the PR and admits one write of
// an escalation. A changed head is itself a reason to escalate when
// allowExternal is set, but only on the first admission: later writes
// require the head that admission saw. An empty head adopts the first read.
func (p publishedPR) escalationCheck(read func(context.Context, string, string) (github.PRSnapshot, error), head string, allowExternal bool) func(context.Context) error {
	pinned := ""
	return func(ctx context.Context) error {
		snap, err := readPRSnapshot(ctx, p, read)
		if err != nil {
			return err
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

// readPRSnapshot honors cancellation even if the snapshot reader succeeds.
func readPRSnapshot(ctx context.Context, p publishedPR, read func(context.Context, string, string) (github.PRSnapshot, error)) (github.PRSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return github.PRSnapshot{}, err
	}
	s, err := read(ctx, p.repo, p.url)
	if ctx.Err() != nil {
		return github.PRSnapshot{}, ctx.Err()
	}
	return s, err
}
