package github

import (
	"context"
	"log/slog"

	"dumb-factory/internal/hostcmd"
)

type Client struct {
	run func(ctx context.Context, args ...string) (string, error)
}

func NewClient(run func(ctx context.Context, args ...string) (string, error)) *Client {
	if run == nil {
		run = hostcmd.GH
	}
	return &Client{run: run}
}

func OpenIssues(ctx context.Context, owner, repo string) ([]Issue, error) {
	return NewClient(nil).OpenIssues(ctx, owner, repo)
}

func OpenPRClaims(ctx context.Context, owner, repo string) ([]OpenPRClaim, error) {
	return NewClient(nil).OpenPRClaims(ctx, owner, repo)
}

func OpenPRs(ctx context.Context, owner, repo string) (OpenPRList, error) {
	return NewClient(nil).OpenPRs(ctx, owner, repo)
}

func OpenPRClaimedIssues(ctx context.Context, owner, repo string) (map[int]string, error) {
	return NewClient(nil).OpenPRClaimedIssues(ctx, owner, repo)
}

func BlockingIssues(ctx context.Context, owner, repo string, iss Issue, openNums map[int]bool, logger *slog.Logger) ([]string, string, error) {
	return NewClient(nil).BlockingIssues(ctx, owner, repo, iss, openNums, logger)
}

func DispatchState(ctx context.Context, owner, repo string, number int) (int, bool, error) {
	return NewClient(nil).DispatchState(ctx, owner, repo, number)
}

func ListOpenReleaseMilestones(ctx context.Context, owner, repo string) ([]MilestoneInfo, error) {
	return NewClient(nil).ListOpenReleaseMilestones(ctx, owner, repo)
}

func GetMilestone(ctx context.Context, owner, repo string, number int) (MilestoneInfo, error) {
	return NewClient(nil).GetMilestone(ctx, owner, repo, number)
}

func CloseMilestone(ctx context.Context, owner, repo string, number int) error {
	return NewClient(nil).CloseMilestone(ctx, owner, repo, number)
}

func ListIssuesByMilestone(ctx context.Context, owner, repo string, milestoneNumber int) ([]Issue, error) {
	return NewClient(nil).ListIssuesByMilestone(ctx, owner, repo, milestoneNumber)
}

func ListAllIssues(ctx context.Context, owner, repo string) ([]Issue, error) {
	return NewClient(nil).ListAllIssues(ctx, owner, repo)
}

func SubIssues(ctx context.Context, owner, repo string, featureNumber int) ([]RelatedIssue, error) {
	return NewClient(nil).SubIssues(ctx, owner, repo, featureNumber)
}

func CloseIssueWithComment(ctx context.Context, owner, repo string, number int, comment string) error {
	return NewClient(nil).CloseIssueWithComment(ctx, owner, repo, number, comment)
}

func FindOpenArchivePR(ctx context.Context, owner, repo string, milestoneNumber int) (ArchivePR, error) {
	return NewClient(nil).FindOpenArchivePR(ctx, owner, repo, milestoneNumber)
}

func ListOpenPRs(ctx context.Context, owner, repo string) ([]PullRequest, error) {
	return NewClient(nil).ListOpenPRs(ctx, owner, repo)
}

func GetIssue(ctx context.Context, owner, repo string, number int) (Issue, error) {
	return NewClient(nil).GetIssue(ctx, owner, repo, number)
}

func FetchPRSnapshot(ctx context.Context, repo, prURL string) (PRSnapshot, error) {
	return NewClient(nil).FetchPRSnapshot(ctx, repo, prURL)
}

func FetchPRReviews(ctx context.Context, repo string, number int) (PRReviews, error) {
	return NewClient(nil).FetchPRReviews(ctx, repo, number)
}

func DraftPR(ctx context.Context, repo, prURL string) error {
	return NewClient(nil).DraftPR(ctx, repo, prURL)
}

func CommentPR(ctx context.Context, repo, prURL, body string) error {
	return NewClient(nil).CommentPR(ctx, repo, prURL, body)
}

func ReadyPR(ctx context.Context, repo, prURL string) error {
	return NewClient(nil).ReadyPR(ctx, repo, prURL)
}

func AddPRLabelIf(ctx context.Context, repo, prURL, label string, guard func(context.Context) error) error {
	return NewClient(nil).AddPRLabelIf(ctx, repo, prURL, label, guard)
}
