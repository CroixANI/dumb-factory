package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
)

// ghRunner and gitRunner are the bounded, cancellable command runners used by
// the host-side helpers. They are package variables so tests can substitute
// fakes.
var (
	ghRunner  = hostcmd.GH
	gitRunner = hostcmd.Git
)

// PublishOptions configures host-side git push and pull request creation after
// a sandboxed coder finishes committing locally.
type PublishOptions struct {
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
	// When empty, PublishPR looks up the issue's milestone via gh.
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
	// "claude", "antigravity", "codex"). When non-empty, PublishPR applies the
	// agent:<provider> label to the created PR on a best-effort basis.
	CoderProvider string
	// CoderModel and CoderEffort are the publishing coder's settings.
	CoderModel  string
	CoderEffort string
	// Logger receives structured logs. Uses slog.Default() when nil.
	Logger *slog.Logger
}

// SyncOriginMain fetches the latest origin/main on the host before invoking an
// offline/sandboxed coder so local branching from origin/main is up to date.
func SyncOriginMain(ctx context.Context, workDir string, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	logger.Debug("fetching origin/main", "work_dir", workDir)
	if _, err := gitRunner(ctx, workDir, "fetch", "origin", "main"); err != nil {
		return fmt.Errorf("git fetch origin main: %w", err)
	}
	return nil
}

// PublishPR validates the local branch committed by the coder, pushes it to
// origin, and creates a pull request via gh (attaching Milestone and ensuring
// a "Closes #<N>" Development link).
func PublishPR(ctx context.Context, opts PublishOptions) (string, error) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	checkout, err := VerifyCheckout(ctx, opts.WorkDir, opts.Repo, opts.Branch)
	if err != nil {
		return "", fmt.Errorf("refusing to publish: %w", err)
	}
	branch := checkout.Branch
	head := checkout.HeadSHA
	if opts.ExpectedHead != "" && !strings.EqualFold(head, opts.ExpectedHead) {
		return "", fmt.Errorf("refusing to publish %q: expected head %s, found %s", branch, opts.ExpectedHead, head)
	}

	aheadRaw, err := gitRunner(ctx, opts.WorkDir, "rev-list", "--count", "refs/remotes/origin/main.."+head)
	if err != nil {
		return "", fmt.Errorf("check commits ahead of origin/main on %q: %w", branch, err)
	}
	ahead, err := strconv.Atoi(strings.TrimSpace(aheadRaw))
	if err != nil || ahead < 1 {
		return "", fmt.Errorf("branch %q has no commits ahead of origin/main", branch)
	}

	logger.Info("pushing branch from host", "branch", branch, "head", head, "commits_ahead", ahead)
	if _, err := gitRunner(ctx, opts.WorkDir, "push", "origin", pushRefspec(head, branch)); err != nil {
		return "", fmt.Errorf("git push origin %s: %w", branch, err)
	}
	// Git push -u only sets tracking for a local branch source. The pinned
	// commit push updates the tracking ref, so associate the branch afterwards.
	if _, err := gitRunner(ctx, opts.WorkDir, "branch", "--set-upstream-to=refs/remotes/origin/"+branch, branch); err != nil {
		logger.Warn("could not set upstream for published branch", "branch", branch, "err", err)
	}

	milestone := strings.TrimSpace(opts.Milestone)
	if milestone == "" && opts.IssueNumber > 0 && opts.Repo != "" {
		if ms, msErr := lookupIssueMilestone(ctx, opts.Repo, opts.IssueNumber); msErr != nil {
			logger.Debug("could not resolve issue milestone; creating PR without milestone",
				"issue", opts.IssueNumber, "err", msErr)
		} else {
			milestone = ms
		}
	}

	title := EnsurePRTitle(opts.Title, opts.IssueTitle, opts.IssueNumber)
	body := EnsurePRBody(opts.Body, opts.Summary, opts.IssueNumber)

	args := []string{
		"pr", "create",
		"--repo", opts.Repo,
		"--head", branch,
		"--base", "main",
		"--title", title,
		"--body", body,
	}
	if milestone != "" {
		args = append(args, "--milestone", milestone)
	}
	if opts.Draft {
		args = append(args, "--draft")
	}

	logger.Info("creating pull request from host",
		"repo", opts.Repo,
		"branch", branch,
		"milestone", milestone,
		"title", title,
		"draft", opts.Draft,
	)
	out, err := ghRunner(ctx, args...)
	if err != nil {
		return "", fmt.Errorf("gh pr create: %w", err)
	}

	prURL := extractPRURL(out)
	if prURL == "" {
		return "", fmt.Errorf("gh pr create returned unexpected output: %q", truncate(out, 200))
	}

	if strings.TrimSpace(opts.CoderProvider) != "" {
		guard := &publishedLabelGuard{
			repo: opts.Repo, prURL: prURL, branch: branch, head: head, draft: opts.Draft,
		}
		labelPublishedPR(ctx, opts, prURL, guard, logger)
	}
	return prURL, nil
}

// labelPublishedPR attaches the attribution labels to a PR this host just
// created. Labeling is best-effort: a failed write never fails publication.
// Every write is preceded by a fresh read through guard, and the first
// denied or unreadable check stops all remaining label writes.
func labelPublishedPR(ctx context.Context, opts PublishOptions, prURL string, guard *publishedLabelGuard, logger *slog.Logger) {
	if err := addAgentLabel(ctx, opts.Repo, prURL, opts.CoderProvider, logger, guard.check); err != nil {
		logger.Warn("failed to apply agent label to published PR",
			"pr", prURL, "provider", opts.CoderProvider, "err", err)
	}
	provider := config.AgentConfig{Provider: opts.CoderProvider}.EffectiveProvider()
	if provider != ProviderClaude && provider != ProviderAntigravity && provider != ProviderCodex {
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
		addCoderSettingLabel(ctx, opts.Repo, prURL, s.key, s.value, s.color, logger, guard.check)
	}
}

// Operator holds that forbid automated writes to a PR. They mirror the labels
// the review loop treats as a hold.
const (
	needsHumanReviewLabel  = "needs-human-review"
	automationStoppedLabel = "automation-stopped"
)

// publishedLabelGuard authorizes each attribution label write on a PR that
// PublishPR has just created. Before every write it reads a fresh snapshot
// and requires the PR to still be the one that was published: same
// repository, branch and pushed head, targeting main, in the expected Draft
// stage, with a complete label set and no hold. The first failure, including
// an unreadable PR or a canceled context, is kept in err and denies every
// later check without another read.
type publishedLabelGuard struct {
	repo, prURL, branch, head string
	draft                     bool
	err                       error
}

// check is the final pre-edit guard passed to addPRLabel.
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
	s, err := github.NewClient(ghRunner).FetchPRSnapshot(ctx, g.repo, g.prURL)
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
		!IsFullCommitSHA(s.HeadSHA) || !IsFullCommitSHA(g.head) {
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

func addCoderSettingLabel(ctx context.Context, repo, prURL, key, value, color string, logger *slog.Logger, guard func(context.Context) error) {
	if value == "" {
		return
	}
	label := key + ":" + value
	if len(label) > 50 || !coderSettingRe.MatchString(value) {
		logger.Warn("skipping invalid coder setting label", "pr", prURL, "setting", key)
		return
	}
	if err := addPRLabel(ctx, repo, prURL, label, color, "Coder "+key+" used for this pull request", logger, guard); err != nil {
		logger.Warn("failed to apply coder setting label", "pr", prURL, "setting", key, "err", err)
	}
}

// EnsurePRTitle returns a clean PR title, preferring coderTitle, then stripping
// issue-template prefixes ("[Task]: ", "[Bug]: ") from issueTitle.
func EnsurePRTitle(coderTitle, issueTitle string, issueNumber int) string {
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

// EnsurePRBody returns the PR body guaranteed to contain a "Closes #<N>"
// closing keyword for issueNumber so GitHub links Development and auto-closes
// the issue on merge.
func EnsurePRBody(coderBody, summary string, issueNumber int) string {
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

// isProtectedBranch reports whether branch must never be pushed by the host
// (empty, detached HEAD, main, or master).
func isProtectedBranch(branch string) bool {
	switch branch {
	case "", "HEAD", "main", "master":
		return true
	}
	return false
}

func lookupIssueMilestone(ctx context.Context, repo string, issueNumber int) (string, error) {
	out, err := ghRunner(ctx, "issue", "view", strconv.Itoa(issueNumber),
		"--repo", repo,
		"--json", "milestone",
	)
	if err != nil {
		return "", err
	}
	var v struct {
		Milestone *struct {
			Title string `json:"title"`
		} `json:"milestone"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return "", err
	}
	if v.Milestone == nil {
		return "", nil
	}
	return strings.TrimSpace(v.Milestone.Title), nil
}

func extractPRURL(out string) string {
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "https://") || strings.HasPrefix(trimmed, "http://") {
			return trimmed
		}
	}
	return ""
}

// PushBranch pushes new commits on an existing feature branch (for example,
// review fixes committed by the coder) to origin. branch is required: it must
// be the branch actually checked out in workDir, and origin must identify
// repo. It refuses protected, detached, invalid or mismatched branches, a
// dirty working tree and branches with no commits ahead of origin/<branch>.
// If expectedHead is set, the checkout must match it. The returned SHA is
// the verified commit sent in the explicit refspec.
func PushBranch(ctx context.Context, repo, workDir, branch, expectedHead string, logger *slog.Logger) (string, error) {
	if logger == nil {
		logger = slog.Default()
	}
	branch = strings.TrimSpace(branch)
	if err := ValidateBranchName(branch); err != nil {
		return "", fmt.Errorf("refusing to push: %w", err)
	}
	checkout, err := VerifyCheckout(ctx, workDir, repo, branch)
	if err != nil {
		return "", fmt.Errorf("refusing to push: %w", err)
	}
	head := checkout.HeadSHA
	if expectedHead != "" && !strings.EqualFold(head, expectedHead) {
		return "", fmt.Errorf("refusing to push %q: expected head %s, found %s", branch, expectedHead, head)
	}

	aheadRaw, err := gitRunner(ctx, workDir, "rev-list", "--count", "refs/remotes/origin/"+branch+".."+head)
	if err != nil {
		// origin/<branch> may be unknown locally; let git push decide.
		logger.Debug("could not count commits ahead of remote branch; pushing anyway",
			"branch", branch, "err", err)
	} else if ahead, convErr := strconv.Atoi(strings.TrimSpace(aheadRaw)); convErr != nil || ahead < 1 {
		return "", fmt.Errorf("branch %q has no new commits ahead of origin/%s", branch, branch)
	}

	logger.Info("pushing branch updates from host", "branch", branch, "head", head)
	if _, err := gitRunner(ctx, workDir, "push", "origin", pushRefspec(head, branch)); err != nil {
		return "", fmt.Errorf("git push origin %s: %w", branch, err)
	}
	return head, nil
}

// CommentPR posts body as a comment on the pull request prURL.
func CommentPR(ctx context.Context, repo, prURL, body string) error {
	if _, err := ghRunner(ctx, "pr", "comment", prURL, "--repo", repo, "--body", body); err != nil {
		return fmt.Errorf("gh pr comment %s: %w", prURL, err)
	}
	return nil
}

// ReadyPR promotes the Draft pull request prURL to Ready for Review.
func ReadyPR(ctx context.Context, repo, prURL string) error {
	if _, err := ghRunner(ctx, "pr", "ready", prURL, "--repo", repo); err != nil {
		return fmt.Errorf("gh pr ready %s: %w", prURL, err)
	}
	return nil
}

// escalationLabelColor is the color used when creating labels through
// AddPRLabel (such as automation-stopped). Red is reserved for escalation;
// agent attribution labels use the distinct colors from agentLabelColor.
const escalationLabelColor = "d93f0b"

// agentLabelPrefix prefixes the attribution label applied to PRs published
// from the host, e.g. "agent:claude".
const agentLabelPrefix = "agent:"

// agentProviderRe restricts provider names usable in an agent label. Commas
// and whitespace are rejected because gh treats --add-label as a list.
var agentProviderRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,42}$`)

// AgentLabel returns the canonical attribution label for provider, such as
// "agent:claude", "agent:antigravity" (also for "agy") or "agent:codex". It
// returns "" when provider is empty or not usable as a label name.
func AgentLabel(provider string) string {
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

// AddPRLabel applies label to the pull request prURL. When the label does not
// exist in repo yet, it is created on a best-effort basis without --force, so
// existing or concurrently created labels keep their name, color and
// description. Only the attachment failure is returned.
func AddPRLabel(ctx context.Context, repo, prURL, label string) error {
	return AddPRLabelIf(ctx, repo, prURL, label, nil)
}

// AddPRLabelIf is AddPRLabel with a final check. guard runs once the label
// exists, immediately before it is attached, so that a PR state change during
// label preparation stops the write. A guard error is returned unchanged and
// nothing is attached.
func AddPRLabelIf(ctx context.Context, repo, prURL, label string, guard func(context.Context) error) error {
	return addPRLabel(ctx, repo, prURL, label, escalationLabelColor, "", slog.Default(), guard)
}

// AddAgentLabel applies the canonical agent:<provider> attribution label to
// the pull request prURL, creating the label only when it is absent. It does
// nothing when provider is empty and returns an error for providers that
// cannot form a valid label or when attaching the label fails.
func AddAgentLabel(ctx context.Context, repo, prURL, provider string, logger *slog.Logger) error {
	return addAgentLabel(ctx, repo, prURL, provider, logger, nil)
}

func addAgentLabel(ctx context.Context, repo, prURL, provider string, logger *slog.Logger, guard func(context.Context) error) error {
	if strings.TrimSpace(provider) == "" {
		return nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	label := AgentLabel(provider)
	if label == "" {
		return fmt.Errorf("invalid coder provider %q for agent label", provider)
	}
	return addPRLabel(ctx, repo, prURL, label, agentLabelColor(label),
		"Pull request authored by the "+strings.TrimPrefix(label, agentLabelPrefix)+" coding agent", logger, guard)
}

func addPRLabel(ctx context.Context, repo, prURL, label, color, description string, logger *slog.Logger, guard func(context.Context) error) error {
	if err := ensureLabel(ctx, repo, label, color, description); err != nil {
		logger.Debug("could not ensure label exists; attempting to attach anyway",
			"label", label, "err", err)
	}
	if guard != nil {
		if err := guard(ctx); err != nil {
			return err
		}
	}
	if _, err := ghRunner(ctx, "pr", "edit", prURL, "--repo", repo, "--add-label", label); err != nil {
		return fmt.Errorf("gh pr edit %s --add-label %s: %w", prURL, label, err)
	}
	return nil
}

// ensureLabel creates label in repo only when it is absent. It never passes
// --force, so an existing label (including one created concurrently between
// the lookup and the create call) is left untouched. When the lookup fails,
// a non-forced create is still attempted because it cannot modify metadata.
func ensureLabel(ctx context.Context, repo, label, color, description string) error {
	exists, lookupErr := labelExists(ctx, repo, label)
	if lookupErr == nil && exists {
		return nil
	}
	args := []string{"label", "create", label, "--repo", repo, "--color", color}
	if description != "" {
		args = append(args, "--description", description)
	}
	if _, err := ghRunner(ctx, args...); err != nil {
		if lookupErr != nil {
			return fmt.Errorf("look up label %s: %w; gh label create: %w", label, lookupErr, err)
		}
		return fmt.Errorf("gh label create %s: %w", label, err)
	}
	return nil
}

// labelExists reports whether repo already has a label named label (GitHub
// label names are case-insensitive).
func labelExists(ctx context.Context, repo, label string) (bool, error) {
	out, err := ghRunner(ctx, "label", "list", "--repo", repo,
		"--search", label, "--json", "name", "--limit", "1000")
	if err != nil {
		return false, fmt.Errorf("gh label list: %w", err)
	}
	var labels []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(out), &labels); err != nil {
		return false, fmt.Errorf("decode gh label list: %w", err)
	}
	for _, l := range labels {
		if strings.EqualFold(l.Name, label) {
			return true, nil
		}
	}
	return false, nil
}

// ReviewFinding is a single reviewer finding rendered by FormatReviewComment.
// It is intentionally independent of the reviewer adapter types.
type ReviewFinding struct {
	// File is the repository-relative path the finding refers to.
	File string
	// Line is the 1-based line number; zero or negative means unknown.
	Line int
	// Severity is a short label such as "error", "warning", or "nit".
	Severity string
	// Comment is the finding text.
	Comment string
}

// FormatReviewComment renders a markdown PR comment describing a single review
// round: a header with round/maxRounds, the reviewer identity, the reviewed
// commit (when headSHA is a full object name), the verdict, the summary, and
// one bullet per finding as "**severity** `file:line` — comment".
func FormatReviewComment(round, maxRounds int, provider, model, headSHA, verdict, summary string, findings []ReviewFinding) string {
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
