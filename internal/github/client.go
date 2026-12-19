package github

import (
	"context"
	"log/slog"

	"dumb-factory/internal/hostcmd"
)

// Client runs GitHub operations through an injected gh command function. It
// holds no mutable state, so independent Clients, and one Client used by
// several goroutines, never share fakes or results.
type Client struct {
	run func(ctx context.Context, args ...string) (string, error)
}

// NewClient returns a Client that executes gh commands with run, which must
// be safe for concurrent use when the Client is. A nil run selects
// hostcmd.GH, the bounded and cancellable production runner.
func NewClient(run func(ctx context.Context, args ...string) (string, error)) *Client {
	if run == nil {
		run = hostcmd.GH
	}
	return &Client{run: run}
}

// The functions below keep the package-level API on a production Client so
// callers do not need to construct one.

// OpenIssues is Client.OpenIssues on the production gh runner.
func OpenIssues(ctx context.Context, owner, repo string) ([]Issue, error) {
	return NewClient(nil).OpenIssues(ctx, owner, repo)
}

// OpenPRClaimedIssues is Client.OpenPRClaimedIssues on the production gh runner.
func OpenPRClaimedIssues(ctx context.Context, owner, repo string) (map[int]string, error) {
	return NewClient(nil).OpenPRClaimedIssues(ctx, owner, repo)
}

// BlockingIssues is Client.BlockingIssues on the production gh runner.
func BlockingIssues(ctx context.Context, owner, repo string, iss Issue, openNums map[int]bool, logger *slog.Logger) ([]string, string, error) {
	return NewClient(nil).BlockingIssues(ctx, owner, repo, iss, openNums, logger)
}

// DispatchState is Client.DispatchState on the production gh runner.
func DispatchState(ctx context.Context, owner, repo string, number int) (int, bool, error) {
	return NewClient(nil).DispatchState(ctx, owner, repo, number)
}

// ListOpenReleaseMilestones is Client.ListOpenReleaseMilestones on the
// production gh runner.
func ListOpenReleaseMilestones(ctx context.Context, owner, repo string) ([]MilestoneInfo, error) {
	return NewClient(nil).ListOpenReleaseMilestones(ctx, owner, repo)
}

// GetMilestone is Client.GetMilestone on the production gh runner.
func GetMilestone(ctx context.Context, owner, repo string, number int) (MilestoneInfo, error) {
	return NewClient(nil).GetMilestone(ctx, owner, repo, number)
}

// CloseMilestone is Client.CloseMilestone on the production gh runner.
func CloseMilestone(ctx context.Context, owner, repo string, number int) error {
	return NewClient(nil).CloseMilestone(ctx, owner, repo, number)
}

// ListIssuesByMilestone is Client.ListIssuesByMilestone on the production gh
// runner.
func ListIssuesByMilestone(ctx context.Context, owner, repo string, milestoneNumber int) ([]Issue, error) {
	return NewClient(nil).ListIssuesByMilestone(ctx, owner, repo, milestoneNumber)
}

// ListAllIssues is Client.ListAllIssues on the production gh runner.
func ListAllIssues(ctx context.Context, owner, repo string) ([]Issue, error) {
	return NewClient(nil).ListAllIssues(ctx, owner, repo)
}

// SubIssues is Client.SubIssues on the production gh runner.
func SubIssues(ctx context.Context, owner, repo string, featureNumber int) ([]RelatedIssue, error) {
	return NewClient(nil).SubIssues(ctx, owner, repo, featureNumber)
}

// CloseIssueWithComment is Client.CloseIssueWithComment on the production gh
// runner.
func CloseIssueWithComment(ctx context.Context, owner, repo string, number int, comment string) error {
	return NewClient(nil).CloseIssueWithComment(ctx, owner, repo, number, comment)
}

// FindOpenArchivePR is Client.FindOpenArchivePR on the production gh runner.
func FindOpenArchivePR(ctx context.Context, owner, repo string, milestoneNumber int) (ArchivePR, error) {
	return NewClient(nil).FindOpenArchivePR(ctx, owner, repo, milestoneNumber)
}

// ListOpenPRs is Client.ListOpenPRs on the production gh runner.
func ListOpenPRs(ctx context.Context, owner, repo string) ([]PullRequest, error) {
	return NewClient(nil).ListOpenPRs(ctx, owner, repo)
}

// GetIssue is Client.GetIssue on the production gh runner.
func GetIssue(ctx context.Context, owner, repo string, number int) (Issue, error) {
	return NewClient(nil).GetIssue(ctx, owner, repo, number)
}

// FetchPRSnapshot is Client.FetchPRSnapshot on the production gh runner.
func FetchPRSnapshot(ctx context.Context, repo, prURL string) (PRSnapshot, error) {
	return NewClient(nil).FetchPRSnapshot(ctx, repo, prURL)
}

// DraftPR is Client.DraftPR on the production gh runner.
func DraftPR(ctx context.Context, repo, prURL string) error {
	return NewClient(nil).DraftPR(ctx, repo, prURL)
}

// CommentPR is Client.CommentPR on the production gh runner.
func CommentPR(ctx context.Context, repo, prURL, body string) error {
	return NewClient(nil).CommentPR(ctx, repo, prURL, body)
}

// ReadyPR is Client.ReadyPR on the production gh runner.
func ReadyPR(ctx context.Context, repo, prURL string) error {
	return NewClient(nil).ReadyPR(ctx, repo, prURL)
}

// AddPRLabelIf is Client.AddPRLabelIf on the production gh runner.
func AddPRLabelIf(ctx context.Context, repo, prURL, label string, guard func(context.Context) error) error {
	return NewClient(nil).AddPRLabelIf(ctx, repo, prURL, label, guard)
}
