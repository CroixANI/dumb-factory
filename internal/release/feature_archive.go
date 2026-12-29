package release

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
)

var (
	ErrFeatureIneligible     = errors.New("feature not eligible for OpenSpec archive")
	ErrFeatureEvidence       = errors.New("feature archive evidence incomplete or contradictory")
	ErrFeatureRequestChanged = errors.New("feature archive request changed")
)

const completedCloseReason = "completed"

type FeatureArchiveRequest struct {
	Repository string
	Feature    github.FeatureIssue
	Children   []string
	Referenced []string
	Changes    []string
	Absent     []string
	MainCommit string
}

func (r FeatureArchiveRequest) NoWork() bool {
	return len(r.Changes) == 0
}

func (r FeatureArchiveRequest) SameEvidence(other FeatureArchiveRequest) bool {
	a, b := r.Feature, other.Feature
	return strings.EqualFold(r.Repository, other.Repository) &&
		a.Number == b.Number && a.Title == b.Title && a.Body == b.Body &&
		a.State == b.State && a.StateReason == b.StateReason &&
		a.IsPullRequest == b.IsPullRequest && a.MilestoneTitle() == b.MilestoneTitle() &&
		(a.Milestone == nil) == (b.Milestone == nil) &&
		slices.Equal(sortedLabels(a.Issue), sortedLabels(b.Issue)) &&
		slices.Equal(r.Children, other.Children) &&
		slices.Equal(r.Referenced, other.Referenced) &&
		slices.Equal(r.Changes, other.Changes)
}

func sortedLabels(iss github.Issue) []string {
	names := iss.LabelNames()
	for i := range names {
		names[i] = strings.ToLower(names[i])
	}
	sort.Strings(names)
	return names
}

type featureArchiveOps struct {
	getFeature          func(ctx context.Context, number int) (github.FeatureIssue, error)
	listAllIssues       func(ctx context.Context) ([]github.Issue, error)
	subIssues           func(ctx context.Context, number int) ([]github.RelatedIssue, error)
	listMilestones      func(ctx context.Context) ([]github.MilestoneInfo, error)
	listMilestoneIssues func(ctx context.Context, ms github.MilestoneInfo) ([]github.Issue, error)
	refreshMain         func(ctx context.Context) (string, error)
	changeExists        func(ctx context.Context, commit, name string) (bool, error)
}

type FeatureArchiveResolver struct {
	owner, repo string
	logger      *slog.Logger
	ops         featureArchiveOps
}

type FeatureArchiveOptions struct {
	Client      *github.Client
	Owner, Repo string
	RepoRoot    string
	Worktrees   *git.WorktreeManager
	Logger      *slog.Logger
	Telemetry   *delivery.Telemetry
}

func NewFeatureArchiveResolver(opts FeatureArchiveOptions) *FeatureArchiveResolver {
	client := opts.Client
	if client == nil {
		client = github.NewClient(nil)
	}
	owner, repo, repoRoot, logger := opts.Owner, opts.Repo, opts.RepoRoot, opts.Logger
	return &FeatureArchiveResolver{
		owner:  owner,
		repo:   repo,
		logger: logger,
		ops: featureArchiveOps{
			getFeature: func(ctx context.Context, n int) (github.FeatureIssue, error) {
				return client.GetFeatureIssue(ctx, owner, repo, n)
			},
			listAllIssues: func(ctx context.Context) ([]github.Issue, error) {
				return client.ListAllIssues(ctx, owner, repo)
			},
			subIssues: func(ctx context.Context, n int) ([]github.RelatedIssue, error) {
				return client.SubIssues(ctx, owner, repo, n)
			},
			listMilestones: func(ctx context.Context) ([]github.MilestoneInfo, error) {
				return client.ListOpenReleaseMilestonesVerified(ctx, owner, repo)
			},
			listMilestoneIssues: func(ctx context.Context, ms github.MilestoneInfo) ([]github.Issue, error) {
				return client.ListMilestoneIssuesVerified(ctx, owner, repo, ms)
			},
			refreshMain: func(ctx context.Context) (string, error) {
				if opts.Worktrees == nil {
					return "", errors.New("feature archive checks require a worktree manager")
				}
				return opts.Worktrees.RefreshMain(ctx, repoRoot, logger)
			},
			changeExists: func(ctx context.Context, commit, name string) (bool, error) {
				return changeExistsAt(ctx, repoRoot, commit, name)
			},
		},
	}
}

func (r *FeatureArchiveResolver) log() *slog.Logger {
	if r.logger == nil {
		return slog.Default()
	}
	return r.logger
}

func (r *FeatureArchiveResolver) Recheck(ctx context.Context, prev FeatureArchiveRequest) (FeatureArchiveRequest, error) {
	fresh, err := r.Resolve(ctx, prev.Feature.Number)
	if err != nil {
		return fresh, err
	}
	if !prev.SameEvidence(fresh) {
		return fresh, fmt.Errorf("%w: feature #%d", ErrFeatureRequestChanged, prev.Feature.Number)
	}
	return fresh, nil
}

func (r *FeatureArchiveResolver) Resolve(ctx context.Context, number int) (FeatureArchiveRequest, error) {
	if number <= 0 {
		return FeatureArchiveRequest{}, fmt.Errorf("%w: invalid feature number %d", ErrFeatureIneligible, number)
	}
	feature, err := r.ops.getFeature(ctx, number)
	if err != nil {
		return FeatureArchiveRequest{}, evidenceError(ctx, fmt.Sprintf("read feature #%d", number), err)
	}
	if err := featureArchiveEligibility(feature, number); err != nil {
		return FeatureArchiveRequest{}, err
	}
	referenced := github.ExtractOpenSpecChanges(feature.Body)
	if len(referenced) == 0 {
		return FeatureArchiveRequest{}, fmt.Errorf("%w: feature #%d has no OpenSpec change references", ErrFeatureIneligible, number)
	}
	children, err := r.closedChildren(ctx, feature)
	if err != nil {
		return FeatureArchiveRequest{}, err
	}
	commit, err := r.ops.refreshMain(ctx)
	if err != nil {
		return FeatureArchiveRequest{}, evidenceError(ctx, "pin origin/main", err)
	}
	if strings.TrimSpace(commit) == "" {
		return FeatureArchiveRequest{}, fmt.Errorf("%w: pin origin/main: empty revision", ErrFeatureEvidence)
	}
	request := FeatureArchiveRequest{
		Repository: r.owner + "/" + r.repo,
		Feature:    feature,
		Children:   children,
		Referenced: referenced,
		MainCommit: commit,
	}
	for _, name := range referenced {
		ok, err := r.ops.changeExists(ctx, commit, name)
		if err != nil {
			return FeatureArchiveRequest{}, evidenceError(ctx, "check openspec/changes/"+name, err)
		}
		if ok {
			request.Changes = append(request.Changes, name)
		} else {
			request.Absent = append(request.Absent, name)
		}
	}
	if request.NoWork() {
		return request, nil
	}
	if err := r.checkReleaseOverlap(ctx, request.Changes); err != nil {
		return FeatureArchiveRequest{}, err
	}
	return request, nil
}

func featureArchiveEligibility(feature github.FeatureIssue, number int) error {
	var problem string
	switch {
	case feature.Number != number:
		return fmt.Errorf("%w: requested #%d, GitHub returned #%d", ErrFeatureEvidence, number, feature.Number)
	case feature.IsPullRequest:
		problem = "is a pull request"
	case !feature.HasLabel(featureLabel):
		problem = "lacks the " + featureLabel + " label"
	case feature.State != "CLOSED":
		problem = "is not closed"
	case feature.StateReason == "":
		problem = "has no close reason"
	case feature.StateReason != completedCloseReason:
		problem = fmt.Sprintf("was closed as %q", feature.StateReason)
	case feature.Milestone != nil:
		problem = fmt.Sprintf("has milestone %q", feature.MilestoneTitle())
	default:
		return nil
	}
	return fmt.Errorf("%w: feature #%d %s", ErrFeatureIneligible, number, problem)
}

func (r *FeatureArchiveResolver) closedChildren(ctx context.Context, feature github.FeatureIssue) ([]string, error) {
	issues, err := r.ops.listAllIssues(ctx)
	if err != nil {
		return nil, evidenceError(ctx, "list repository issues", err)
	}
	var native []github.RelatedIssue
	if r.ops.subIssues != nil {
		native, err = r.ops.subIssues(ctx, feature.Number)
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.Is(err, github.ErrUnsupported):
			r.log().Debug("feature archive: native sub-issues unsupported; using textual children",
				"feature", feature.Number, "err", err)
			native = nil
		case err != nil:
			return nil, evidenceError(ctx, fmt.Sprintf("read sub-issues of #%d", feature.Number), err)
		}
	}
	return evaluateArchiveChildren(feature.Issue, issues, native, r.owner, r.repo)
}

func evaluateArchiveChildren(feature github.Issue, issues []github.Issue, native []github.RelatedIssue, owner, repo string) ([]string, error) {
	listed := make(map[int]string, len(issues))
	for _, iss := range issues {
		state := strings.ToUpper(iss.State)
		if prev, ok := listed[iss.Number]; ok && prev != state {
			return nil, fmt.Errorf("%w: issue #%d listed as %s and %s", ErrFeatureEvidence, iss.Number, prev, state)
		}
		listed[iss.Number] = state
	}
	if state, ok := listed[feature.Number]; !ok || state != "CLOSED" {
		return nil, fmt.Errorf("%w: repository listing shows feature #%d as %q", ErrFeatureEvidence, feature.Number, state)
	}

	nativeLocal := make(map[int]string)
	foreign := make(map[string]string)
	var local []int
	for _, sub := range native {
		state := strings.ToUpper(sub.State)
		if sub.InRepo(owner, repo) {
			if prev, ok := nativeLocal[sub.Number]; ok && prev != state {
				return nil, fmt.Errorf("%w: sub-issue #%d reported as %s and %s", ErrFeatureEvidence, sub.Number, prev, state)
			}
			nativeLocal[sub.Number] = state
			local = append(local, sub.Number)
			continue
		}
		ref := strings.ToLower(sub.Ref(owner, repo))
		if prev, ok := foreign[ref]; ok && prev != state {
			return nil, fmt.Errorf("%w: sub-issue %s reported as %s and %s", ErrFeatureEvidence, ref, prev, state)
		}
		foreign[ref] = state
	}

	var open []string
	var children []string
	for _, n := range github.ExtractFeatureChildTasks(feature, issues, local) {
		ref := "#" + strconv.Itoa(n)
		state, ok := listed[n]
		if !ok {
			return nil, fmt.Errorf("%w: child %s cannot be verified", ErrFeatureEvidence, ref)
		}
		if nativeState, ok := nativeLocal[n]; ok && nativeState != state {
			return nil, fmt.Errorf("%w: child %s is %s in sub-issues and %s in the issue listing", ErrFeatureEvidence, ref, nativeState, state)
		}
		if state != "CLOSED" {
			open = append(open, ref)
		}
		children = append(children, ref)
	}
	foreignRefs := make([]string, 0, len(foreign))
	for ref := range foreign {
		foreignRefs = append(foreignRefs, ref)
	}
	sort.Strings(foreignRefs)
	for _, ref := range foreignRefs {
		if foreign[ref] != "CLOSED" {
			open = append(open, ref)
		}
		children = append(children, ref)
	}
	switch {
	case len(open) > 0:
		return nil, fmt.Errorf("%w: feature #%d has children without confirmed closure: %s", ErrFeatureIneligible, feature.Number, strings.Join(open, ", "))
	case len(children) == 0:
		return nil, fmt.Errorf("%w: feature #%d has no child tasks", ErrFeatureIneligible, feature.Number)
	}
	return children, nil
}

func (r *FeatureArchiveResolver) checkReleaseOverlap(ctx context.Context, selected []string) error {
	milestones, err := r.ops.listMilestones(ctx)
	if err != nil {
		return evidenceError(ctx, "list open release milestones", err)
	}
	wanted := make(map[string]bool, len(selected))
	for _, name := range selected {
		wanted[name] = true
	}
	var overlaps []string
	for _, ms := range milestones {
		issues, err := r.ops.listMilestoneIssues(ctx, ms)
		if err != nil {
			return evidenceError(ctx, fmt.Sprintf("list issues of milestone %q", ms.Title), err)
		}
		for _, name := range milestoneChangeReferences(ms, issues) {
			if wanted[name] {
				overlaps = append(overlaps, name+" ("+ms.Title+")")
			}
		}
	}
	if len(overlaps) > 0 {
		return fmt.Errorf("%w: open release milestones own %s", ErrFeatureIneligible, strings.Join(overlaps, ", "))
	}
	return nil
}

func evidenceError(ctx context.Context, action string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return fmt.Errorf("%w: %s: %w", ErrFeatureEvidence, action, err)
}
