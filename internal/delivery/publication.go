package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

var errPRWatched = errors.New("PR is already watched by another owner")

type publishRequest struct {
	onPublished   func(string)
	repo, workDir string
	registry      *prRegistry
	checkout      git.VerifiedCheckout
	supplied      *github.PRInfo
	draft         bool
	create        publishOptions
	beforeRepair  func(ctx context.Context) escalationReason
	beforeCreate  func(ctx context.Context, head string) error
	checkHead     func(ctx context.Context, head, noRepair string) (bool, error)
}

type publication struct {
	url      string
	number   int
	head     string
	supplied bool
	watched  string
	gate     gateResult
	err      error
}

func (p publication) gateStopped() bool {
	return p.err == nil && p.gate != gateClean && p.gate != gateRepaired
}

func (p *publication) checksWithheld(r *conflictRepairer) bool {
	if p.gate != gateChecksFailed {
		return false
	}
	p.err = r.checkErr
	return true
}

func (p *publication) track(req publishRequest, r *conflictRepairer, head string) {
	if !r.trackPR(req.registry, p.url, head) {
		p.err = errPRWatched
		return
	}
	p.watched = p.url
	if req.onPublished != nil {
		req.onPublished(p.url)
	}
}

func publish(ctx context.Context, req publishRequest, r *conflictRepairer) publication {
	pub := publication{supplied: req.supplied != nil}
	if req.supplied != nil {
		pub.url = req.supplied.URL
		r.draft = req.supplied.IsDraft
		pub.track(req, r, req.checkout.HeadSHA)
		if pub.err != nil {
			return pub
		}
	}
	pub.gate = r.ensureClean(ctx, req.beforeRepair)
	for !pub.checksWithheld(r) && req.checkHead != nil && !pub.gateStopped() {
		repaired, err := req.checkHead(ctx, r.head, checkRepairRefusal(req.supplied != nil))
		if err != nil {
			pub.err = err
			return pub
		}
		if !repaired {
			break
		}
		pub.gate = r.ensureClean(ctx, req.beforeRepair)
	}
	if pub.err != nil {
		return pub
	}
	if pub.gateStopped() {
		return pub
	}
	pub.head = r.head
	if req.supplied != nil {
		return pub
	}
	if req.beforeCreate != nil {
		if err := req.beforeCreate(ctx, r.head); err != nil {
			pub.err = err
			return pub
		}
	}

	opts := req.create
	opts.Repo, opts.WorkDir, opts.Branch = req.repo, req.workDir, req.checkout.Branch
	opts.RepoDir = r.repoDir
	opts.ExpectedHead, opts.Draft, opts.Logger = r.head, req.draft, r.log()
	url, err := productionPublisher().publishPR(ctx, opts)
	if err != nil {
		pub.err = err
		return pub
	}
	pub.url = url
	repo, number, err := github.ParsePRURL(url)
	if err == nil && !strings.EqualFold(repo, req.repo) {
		err = fmt.Errorf("PR %s belongs to %s, not configured repository %s", url, repo, req.repo)
	}
	if err != nil {
		pub.err = fmt.Errorf("verify created PR URL: %w", err)
		return pub
	}
	pub.number = number
	r.draft = req.draft
	pub.track(req, r, r.head)
	return pub
}

func issuePROptions(issue *github.Issue, resp *runner.CoderResult, coder *runner.SubprocessCoder) publishOptions {
	return publishOptions{
		IssueNumber:   issue.Number,
		IssueTitle:    issue.Title,
		Milestone:     issue.MilestoneTitle(),
		Title:         deref(resp.PRTitle),
		Body:          deref(resp.PRBody),
		Summary:       resp.Summary,
		CoderProvider: coder.EffectiveProvider(),
		CoderModel:    coder.Model,
		CoderEffort:   coder.Effort,
	}
}

func archivePROptions(ms github.MilestoneInfo, resp *runner.CoderResult, coder *runner.SubprocessCoder) publishOptions {
	return publishOptions{
		IssueNumber:   0,
		IssueTitle:    "spec: archive OpenSpec changes for " + ms.Title,
		Milestone:     ms.Title,
		Title:         deref(resp.PRTitle),
		Body:          deref(resp.PRBody),
		Summary:       resp.Summary,
		CoderProvider: coder.EffectiveProvider(),
		CoderModel:    coder.Model,
		CoderEffort:   coder.Effort,
	}
}
