package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/runner"
)

// publisher performs the host-side publication, verification and label-guard
// operations through the git and GitHub adapters it was built with. It keeps
// no per-call state in the publisher itself (each publication builds its own
// label guard), so publishers built with different runners never share
// runners, fakes or results. Goroutines that use one publisher do share its
// runners: concurrent use requires runners that are safe for concurrent use.
// Delivery builds a production publisher where it publishes.
type publisher struct {
	git git.Checker
	gh  *github.Client
	// now is the clock that dates a pull request create call.
	now func() time.Time
}

// newPublisher returns a publisher that runs git with gitRun and gh with
// ghRun. A nil runner selects the bounded, cancellable production runner of
// the matching adapter.
func newPublisher(gitRun git.Runner, ghRun func(ctx context.Context, args ...string) (string, error)) *publisher {
	return &publisher{git: git.NewChecker(gitRun), gh: github.NewClient(ghRun), now: time.Now}
}

// productionPublisher returns a publisher backed by hostcmd.Git and hostcmd.GH.
func productionPublisher() *publisher {
	return newPublisher(hostcmd.Git, hostcmd.GH)
}

// publishOptions configures host-side git push and pull request creation after
// a sandboxed coder finishes committing locally.
type publishOptions struct {
	// Repo is the GitHub repository in "owner/repo" format.
	Repo string
	// WorkDir is the git working directory containing the committed branch.
	WorkDir string
	// Branch is the git branch name to push. If empty, HEAD's branch name is used.
	Branch string
	// ExpectedHead is the commit verified by the publication gate, if set.
	ExpectedHead string
	// IssueNumber is the GitHub issue number being implemented.
	IssueNumber int
	// IssueTitle is the fallback source for the PR title when Title is empty.
	IssueTitle string
	// Milestone is the optional GitHub milestone title to attach to the PR.
	// When empty, publishPR looks up the issue's milestone via gh.
	Milestone string
	// Title is the preferred pull request title from the coder.
	Title string
	// Body is the preferred pull request body from the coder.
	Body string
	// Summary is used as the PR body fallback when Body is empty.
	Summary string
	// Draft opens the pull request as a Draft (appends --draft to gh pr create).
	Draft bool
	// CoderProvider is the effective provider of the coding agent (e.g.
	// "claude", "antigravity", "codex"). When non-empty, publishPR applies the
	// agent:<provider> label to the created PR on a best-effort basis.
	CoderProvider string
	// CoderModel and CoderEffort are the publishing coder's settings.
	CoderModel  string
	CoderEffort string
	// Logger receives structured logs. Uses slog.Default() when nil.
	Logger *slog.Logger
}

// publishPR validates the local branch committed by the coder, pushes it to
// origin (git.Checker.PushNewBranch), and creates a pull request via gh (attaching Milestone and ensuring
// a "Closes #<N>" Development link).
func (p *publisher) publishPR(ctx context.Context, opts publishOptions) (string, error) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	checkout, err := p.git.PushNewBranch(ctx, opts.Repo, opts.WorkDir, opts.Branch, opts.ExpectedHead, logger)
	if err != nil {
		return "", err
	}
	branch := checkout.Branch
	head := checkout.HeadSHA

	milestone := strings.TrimSpace(opts.Milestone)
	if milestone == "" && opts.IssueNumber > 0 && opts.Repo != "" {
		if ms, msErr := p.gh.IssueMilestone(ctx, opts.Repo, opts.IssueNumber); msErr != nil {
			logger.Debug("could not resolve issue milestone; creating PR without milestone",
				"issue", opts.IssueNumber, "err", msErr)
		} else {
			milestone = ms
		}
	}

	title := ensurePRTitle(opts.Title, opts.IssueTitle, opts.IssueNumber)
	body := ensurePRBody(opts.Body, opts.Summary, opts.IssueNumber)

	logger.Info("creating pull request from host",
		"repo", opts.Repo,
		"branch", branch,
		"milestone", milestone,
		"title", title,
		"draft", opts.Draft,
	)
	req := github.CreatePRRequest{
		Repo:      opts.Repo,
		Head:      branch,
		Base:      "main",
		Title:     title,
		Body:      body,
		Milestone: milestone,
		Draft:     opts.Draft,
	}
	started := p.now()
	prURL, err := p.gh.CreatePR(ctx, req)
	if err != nil {
		var ok bool
		if prURL, ok = p.confirmCreatedPR(ctx, req, head, started, p.now(), logger); !ok {
			return "", err
		}
	}

	if strings.TrimSpace(opts.CoderProvider) != "" {
		guard := &publishedLabelGuard{
			gh: p.gh, repo: opts.Repo, prURL: prURL, branch: branch, head: head, draft: opts.Draft,
		}
		p.labelPublishedPR(ctx, opts, prURL, guard, logger)
	}
	return prURL, nil
}

// confirmCreatedPR decides whether a gh pr create that reported an error or
// printed no URL still created the pull request. While ctx is live it makes
// one candidate lookup (github.Client.ConfirmCreatedPR) and then reads the
// candidate once through the label guard, so holds, labels, head, Draft stage
// and an archive milestone are judged exactly as before every label write.
// The create is never repeated and nothing is written. Any doubt, including a
// canceled ctx at any boundary, returns false so the caller keeps the original
// create error. Neither that error nor GitHub's output is logged.
func (p *publisher) confirmCreatedPR(ctx context.Context, req github.CreatePRRequest, head string, started, finished time.Time, logger *slog.Logger) (string, bool) {
	if ctx.Err() != nil {
		return "", false
	}
	prURL, err := p.gh.ConfirmCreatedPR(ctx, req, head, started, finished)
	if err != nil || ctx.Err() != nil {
		logger.Debug("could not confirm the pull request after a failed create", "branch", req.Head)
		return "", false
	}
	guard := &publishedLabelGuard{
		gh: p.gh, repo: req.Repo, prURL: prURL, branch: req.Head, head: head, draft: req.Draft,
	}
	if err := guard.check(ctx); err != nil {
		logger.Debug("created pull request failed verification; not adopting it", "branch", req.Head)
		return "", false
	}
	logger.Warn("gh pr create reported an error, but GitHub shows the exact expected pull request; not creating again",
		"pr", prURL, "branch", req.Head)
	return prURL, true
}

// labelPublishedPR attaches the attribution labels to a PR this host just
// created. Labeling is best-effort: a failed write never fails publication.
// Every write is preceded by a fresh read through guard, and the first
// denied or unreadable check stops all remaining label writes.
func (p *publisher) labelPublishedPR(ctx context.Context, opts publishOptions, prURL string, guard *publishedLabelGuard, logger *slog.Logger) {
	if err := p.addAgentLabel(ctx, opts.Repo, prURL, opts.CoderProvider, logger, guard.check); err != nil {
		logger.Warn("failed to apply agent label to published PR",
			"pr", prURL, "provider", opts.CoderProvider, "err", err)
	}
	provider := config.AgentConfig{Provider: opts.CoderProvider}.EffectiveProvider()
	if provider != config.ProviderClaude && provider != config.ProviderAntigravity && provider != config.ProviderCodex {
		return
	}
	for _, s := range []struct{ key, value, color string }{
		{"model", opts.CoderModel, "bfdadc"},
		{"effort", opts.CoderEffort, "d4c5f9"},
	} {
		if guard.err != nil {
			logger.Warn("skipping coder setting label: published PR state is not verified",
				"pr", prURL, "setting", s.key, "err", guard.err)
			continue
		}
		p.addCoderSettingLabel(ctx, opts.Repo, prURL, s.key, s.value, s.color, logger, guard.check)
	}
}

// publishedLabelGuard authorizes each attribution label write on a PR that
// publishPR has just created. Before every write it reads a fresh snapshot
// and requires the PR to still be the one that was published: same
// repository, branch and pushed head, targeting main, in the expected Draft
// stage, with a complete label set and no hold. The first failure, including
// an unreadable PR or a canceled context, is kept in err and denies every
// later check without another read. Every read goes through gh, the client of
// the publisher that created the PR.
type publishedLabelGuard struct {
	gh                        *github.Client
	repo, prURL, branch, head string
	draft                     bool
	err                       error
}

// check is the final pre-edit guard passed to github.Client.AddPRLabel.
func (g *publishedLabelGuard) check(ctx context.Context) error {
	if g.err == nil {
		g.err = g.verify(ctx)
	}
	return g.err
}

func (g *publishedLabelGuard) verify(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s, err := g.gh.FetchPRSnapshot(ctx, g.repo, g.prURL)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err != nil {
		return fmt.Errorf("read published PR: %w", err)
	}
	repo, number, err := github.ParsePRURL(g.prURL)
	if err != nil || !strings.EqualFold(repo, g.repo) || !s.URLVerified || s.Number != number {
		return errors.New("published PR identity unverified")
	}
	if s.IsMerged() || s.IsClosed() || !strings.EqualFold(s.State, "OPEN") {
		return fmt.Errorf("published PR is %s, not open", s.State)
	}
	if !s.SameRepo || s.BaseRefName != "main" || s.HeadRefName != g.branch ||
		!git.IsFullCommitSHA(s.HeadSHA) || !git.IsFullCommitSHA(g.head) {
		return errors.New("published PR source, base or head unverified")
	}
	if !strings.EqualFold(s.HeadSHA, g.head) {
		return fmt.Errorf("published PR head moved from %s to %s", g.head, s.HeadSHA)
	}
	if !s.DraftKnown || s.IsDraft != g.draft {
		return fmt.Errorf("published PR is not in the expected Draft stage (draft=%t)", g.draft)
	}
	if !s.LabelsComplete {
		return errors.New("published PR labels are incomplete")
	}
	for _, name := range s.Labels {
		if strings.TrimSpace(name) == "" {
			return errors.New("published PR has an unnamed label")
		}
	}
	if s.HasLabel(needsHumanReviewLabel) || s.HasLabel(automationStoppedLabel) {
		return errors.New("published PR is held for a human")
	}
	if number := github.ParseArchiveBranch(g.branch); number > 0 {
		if s.MilestoneNumber != number {
			return fmt.Errorf("archive PR milestone %d does not match branch milestone %d", s.MilestoneNumber, number)
		}
	} else if strings.HasPrefix(g.branch, strings.TrimSuffix(github.ArchiveBranchName(0), "0")) {
		return errors.New("published PR uses a malformed archive branch name")
	}
	return nil
}

// Keep each public label a single CLI argument and within GitHub's 50-character limit.
var coderSettingRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/+-]*$`)

func (p *publisher) addCoderSettingLabel(ctx context.Context, repo, prURL, key, value, color string, logger *slog.Logger, guard func(context.Context) error) {
	if value == "" {
		return
	}
	label := key + ":" + value
	if len(label) > 50 || !coderSettingRe.MatchString(value) {
		logger.Warn("skipping invalid coder setting label", "pr", prURL, "setting", key)
		return
	}
	if err := p.gh.AddPRLabel(ctx, repo, prURL, github.PRLabel{
		Name:        label,
		Color:       color,
		Description: "Coder " + key + " used for this pull request",
	}, logger, guard); err != nil {
		logger.Warn("failed to apply coder setting label", "pr", prURL, "setting", key, "err", err)
	}
}

// ensurePRTitle returns a clean PR title, preferring coderTitle, then stripping
// issue-template prefixes ("[Task]: ", "[Bug]: ") from issueTitle.
func ensurePRTitle(coderTitle, issueTitle string, issueNumber int) string {
	if t := strings.TrimSpace(coderTitle); t != "" {
		return t
	}
	t := strings.TrimSpace(issueTitle)
	for _, prefix := range []string{"[Task]:", "[Bug]:", "[Feature]:"} {
		if strings.HasPrefix(strings.ToLower(t), strings.ToLower(prefix)) {
			t = strings.TrimSpace(t[len(prefix):])
			break
		}
	}
	if t != "" {
		return t
	}
	return fmt.Sprintf("Implement issue #%d", issueNumber)
}

// ensurePRBody returns the PR body guaranteed to contain a "Closes #<N>"
// closing keyword for issueNumber so GitHub links Development and auto-closes
// the issue on merge.
func ensurePRBody(coderBody, summary string, issueNumber int) string {
	body := strings.TrimSpace(coderBody)
	if body == "" {
		body = strings.TrimSpace(summary)
	}
	if issueNumber <= 0 {
		return body
	}

	re := regexp.MustCompile(fmt.Sprintf(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s+#%d\b`, issueNumber))
	if re.MatchString(body) {
		return body
	}
	if body == "" {
		return fmt.Sprintf("Closes #%d", issueNumber)
	}
	return fmt.Sprintf("%s\n\nCloses #%d", body, issueNumber)
}

// agentProviderRe restricts provider names usable in an agent label. Commas
// and whitespace are rejected because gh treats --add-label as a list.
var agentProviderRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,42}$`)

// agentLabel returns the canonical attribution label for provider, such as
// "agent:claude", "agent:antigravity" (also for "agy") or "agent:codex". It
// returns "" when provider is empty or not usable as a label name.
func agentLabel(provider string) string {
	if strings.TrimSpace(provider) == "" {
		return ""
	}
	canonical := config.AgentConfig{Provider: provider}.EffectiveProvider()
	if !agentProviderRe.MatchString(canonical) {
		return ""
	}
	return agentLabelPrefix + canonical
}

// agentLabelColor returns the color used when creating an agent label. Each
// known provider has its own color and none of them is the escalation red.
func agentLabelColor(label string) string {
	switch strings.TrimPrefix(label, agentLabelPrefix) {
	case config.ProviderClaude:
		return "c5def5"
	case config.ProviderAntigravity:
		return "1d76db"
	case config.ProviderCodex:
		return "0e8a16"
	}
	return "5319e7"
}

// addAgentLabel applies the canonical agent:<provider> attribution label to
// the pull request prURL, creating the label only when it is absent. It does
// nothing when provider is empty and returns an error for providers that
// cannot form a valid label or when attaching the label fails.
func (p *publisher) addAgentLabel(ctx context.Context, repo, prURL, provider string, logger *slog.Logger, guard func(context.Context) error) error {
	if strings.TrimSpace(provider) == "" {
		return nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	label := agentLabel(provider)
	if label == "" {
		return fmt.Errorf("invalid coder provider %q for agent label", provider)
	}
	return p.gh.AddPRLabel(ctx, repo, prURL, github.PRLabel{
		Name:        label,
		Color:       agentLabelColor(label),
		Description: "Pull request authored by the " + strings.TrimPrefix(label, agentLabelPrefix) + " coding agent",
	}, logger, guard)
}

// formatReviewComment renders a markdown PR comment describing a single review
// round: a header with round/maxRounds, the reviewer identity, the reviewed
// commit (when headSHA is a full object name), the verdict, the summary, and
// one bullet per finding as "**severity** `file:line` — comment".
func formatReviewComment(round, maxRounds int, provider, model, headSHA, verdict, summary string, findings []runner.ReviewComment) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Automated review — round %d/%d\n\n", round, maxRounds)

	reviewer := strings.TrimSpace(provider)
	if reviewer == "" {
		reviewer = "unknown"
	}
	if m := strings.TrimSpace(model); m != "" {
		reviewer += " (" + m + ")"
	}
	fmt.Fprintf(&b, "**Reviewer:** %s\n", reviewer)
	if sha := strings.TrimSpace(headSHA); git.IsCommitID(sha) {
		fmt.Fprintf(&b, "**Reviewed commit:** `%s`\n", sha)
	}

	verdictText := strings.TrimSpace(verdict)
	switch verdictText {
	case "approve":
		verdictText = "✅ approve"
	case "request_changes":
		verdictText = "❌ request_changes"
	case "":
		verdictText = "unknown"
	}
	fmt.Fprintf(&b, "**Verdict:** %s\n", verdictText)

	if s := strings.TrimSpace(summary); s != "" {
		fmt.Fprintf(&b, "\n### Summary\n\n%s\n", s)
	}

	if len(findings) == 0 {
		b.WriteString("\n_No findings._\n")
		return b.String()
	}

	fmt.Fprintf(&b, "\n### Findings (%d)\n\n", len(findings))
	for _, f := range findings {
		sev := strings.TrimSpace(f.Severity)
		if sev == "" {
			sev = "info"
		}
		loc := strings.TrimSpace(f.File)
		if loc == "" {
			loc = "general"
		} else if f.Line > 0 {
			loc = fmt.Sprintf("%s:%d", loc, f.Line)
		}
		comment := strings.Join(strings.Fields(f.Comment), " ")
		fmt.Fprintf(&b, "- **%s** `%s` — %s\n", sev, loc, comment)
	}
	return b.String()
}
