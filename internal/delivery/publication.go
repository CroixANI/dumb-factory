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

// The Issue and archive scenarios publish the same way: verify the checkout
// and any PR the coder supplied, gate the branch against main, then adopt the
// supplied PR or have the host push and create one, and hand the PR with its
// repair state to monitoring. publish owns the gate, the creation and the
// tracking handoff; each scenario verifies, builds its explicit PR parameters
// and maps the outcome itself.
//
// What stays with the scenario: Issue has the worker's lifetime, the Draft
// stage required by automated review, the closing keyword and the issue's
// milestone, and maps to Result. Archive has a named worktree,
// identity and attribution admission of a supplied PR, no closing keyword and
// no review, and maps to errors.

// errPRWatched reports that another owner already tracks the PR.
var errPRWatched = errors.New("PR is already watched by another owner")

// publishRequest is a verified branch ready to become a tracked PR.
type publishRequest struct {
	repo, workDir string
	// registry receives the PR's repair state; nil keeps it private.
	registry *prRegistry
	// checkout and supplied come from runner.VerifyPublication. supplied is nil
	// when the host has to create the PR.
	checkout git.VerifiedCheckout
	supplied *runner.PRInfo
	// draft is the stage of a host-created PR, which is also required of a
	// supplied one by verification. A supplied PR is gated at the stage in
	// supplied.IsDraft, which the scenario keeps current.
	draft bool
	// create holds the scenario's explicit parameters of a created PR (issue
	// number, milestone, title, attribution). The rest comes from the request.
	create runner.PublishOptions
}

// publication is the outcome of publish. It succeeded when err is nil and the
// gate did not stop it.
type publication struct {
	// url is the supplied or created PR, empty before one exists.
	url string
	// number is the PR number of a created PR, read from its verified URL.
	number int
	// head is the gated local head, the one that was or is being published.
	head string
	// supplied reports that the coder, not the host, created the PR.
	supplied bool
	// watched is the PR acquired in the registry; its owner releases it, also
	// when publication stopped after the acquisition.
	watched string
	// gate is the conflict gate result; anything but clean or repaired stopped
	// publication before a PR was created. It is only meaningful when err is nil.
	gate gateResult
	// err is errPRWatched, the failure of the host's PR creation, or a created
	// URL that is not a pull request of the configured repository.
	err error
}

// gateStopped reports that the conflict gate ran and did not leave a clean
// head. It is false after an early error, when the gate never ran.
func (p publication) gateStopped() bool {
	return p.err == nil && p.gate != gateClean && p.gate != gateRepaired
}

// publish takes a verified branch to a tracked PR. A supplied PR is tracked
// before its first gate, a created one right after creation; either inherits
// the repairs already spent on the branch. The host only creates a PR from the
// head the gate verified.
func publish(ctx context.Context, req publishRequest, r *conflictRepairer) publication {
	pub := publication{supplied: req.supplied != nil}
	if req.supplied != nil {
		pub.url = req.supplied.URL
		r.draft = req.supplied.IsDraft
		if !r.trackPR(req.registry, pub.url, req.checkout.HeadSHA) {
			pub.err = errPRWatched
			return pub
		}
		pub.watched = pub.url
	}
	pub.gate = r.ensureClean(ctx, nil)
	if pub.gateStopped() {
		return pub
	}
	pub.head = r.head
	if req.supplied != nil {
		return pub
	}

	opts := req.create
	opts.Repo, opts.WorkDir, opts.Branch = req.repo, req.workDir, req.checkout.Branch
	opts.ExpectedHead, opts.Draft, opts.Logger = r.head, req.draft, r.log()
	url, err := runner.PublishPR(ctx, opts)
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
	if !r.trackPR(req.registry, url, r.head) {
		pub.err = errPRWatched
		return pub
	}
	pub.watched = url
	return pub
}

// issuePROptions are the parameters of a host-created Issue PR. The issue
// number adds the closing keyword, so merging closes the issue, and the issue's
// milestone is attached.
func issuePROptions(issue *github.Issue, resp *runner.CoderResult, coder *runner.SubprocessCoder) runner.PublishOptions {
	return runner.PublishOptions{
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

// archivePROptions are the parameters of a host-created archive PR. It has no
// issue number: no closing keyword, so merging never closes an issue, and no
// milestone lookup. The milestone is attached explicitly.
func archivePROptions(ms github.MilestoneInfo, resp *runner.CoderResult, coder *runner.SubprocessCoder) runner.PublishOptions {
	return runner.PublishOptions{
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
