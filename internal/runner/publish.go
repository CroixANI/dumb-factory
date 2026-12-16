package runner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"dumb-factory/internal/config"
)

// ghRunner and gitRunner are the command runners used by the host-side publish
// helpers. They are package variables so tests can substitute fakes.
var (
	ghRunner  = ghRunPR
	gitRunner = gitRunDir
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
	// Logger receives structured logs. Uses slog.Default() when nil.
	Logger *slog.Logger
}

// SyncOriginMain fetches the latest origin/main on the host before invoking an
// offline/sandboxed coder so local branching from origin/main is up to date.
func SyncOriginMain(workDir string, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	logger.Debug("fetching origin/main", "work_dir", workDir)
	if _, err := gitRunner(workDir, "fetch", "origin", "main"); err != nil {
		return fmt.Errorf("git fetch origin main: %w", err)
	}
	return nil
}

// PublishPR validates the local branch committed by the coder, pushes it to
// origin, and creates a pull request via gh (attaching Milestone and ensuring
// a "Closes #<N>" Development link).
func PublishPR(opts PublishOptions) (string, error) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	branch := strings.TrimSpace(opts.Branch)
	if branch == "" {
		b, err := gitRunner(opts.WorkDir, "rev-parse", "--abbrev-ref", "HEAD")
		if err != nil {
			return "", fmt.Errorf("detect current branch: %w", err)
		}
		branch = b
	}
	if isProtectedBranch(branch) {
		return "", fmt.Errorf("refusing to publish protected or detached branch %q", branch)
	}

	dirty, err := gitRunner(opts.WorkDir, "status", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("check git status: %w", err)
	}
	if dirty != "" {
		return "", fmt.Errorf("working tree has uncommitted changes on branch %q; refusing to push", branch)
	}

	aheadRaw, err := gitRunner(opts.WorkDir, "rev-list", "--count", "origin/main.."+branch)
	if err != nil {
		return "", fmt.Errorf("check commits ahead of origin/main on %q: %w", branch, err)
	}
	ahead, err := strconv.Atoi(strings.TrimSpace(aheadRaw))
	if err != nil || ahead < 1 {
		return "", fmt.Errorf("branch %q has no commits ahead of origin/main", branch)
	}

	logger.Info("pushing branch from host", "branch", branch, "commits_ahead", ahead)
	if _, err := gitRunner(opts.WorkDir, "push", "-u", "origin", branch); err != nil {
		return "", fmt.Errorf("git push origin %s: %w", branch, err)
	}

	milestone := strings.TrimSpace(opts.Milestone)
	if milestone == "" && opts.IssueNumber > 0 && opts.Repo != "" {
		if ms, msErr := lookupIssueMilestone(opts.Repo, opts.IssueNumber); msErr != nil {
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
	out, err := ghRunner(args...)
	if err != nil {
		return "", fmt.Errorf("gh pr create: %w", err)
	}

	prURL := extractPRURL(out)
	if prURL == "" {
		return "", fmt.Errorf("gh pr create returned unexpected output: %q", truncate(out, 200))
	}

	if strings.TrimSpace(opts.CoderProvider) != "" {
		if err := AddAgentLabel(opts.Repo, prURL, opts.CoderProvider, logger); err != nil {
			logger.Warn("failed to apply agent label to published PR",
				"pr", prURL, "provider", opts.CoderProvider, "err", err)
		}
	}
	return prURL, nil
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

func lookupIssueMilestone(repo string, issueNumber int) (string, error) {
	out, err := ghRunner("issue", "view", strconv.Itoa(issueNumber),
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

func gitRunDir(dir string, args ...string) (string, error) {
	fullArgs := append([]string{"-C", dir}, args...)
	cmd := exec.Command("git", fullArgs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// PushBranch pushes new commits on an existing feature branch (for example,
// review fixes committed by the coder) to origin. It refuses protected or
// detached branches, a dirty working tree, and branches with no commits ahead
// of origin/<branch>.
func PushBranch(workDir, branch string, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	branch = strings.TrimSpace(branch)
	if isProtectedBranch(branch) {
		return fmt.Errorf("refusing to push protected or detached branch %q", branch)
	}

	dirty, err := gitRunner(workDir, "status", "--porcelain")
	if err != nil {
		return fmt.Errorf("check git status: %w", err)
	}
	if dirty != "" {
		return fmt.Errorf("working tree has uncommitted changes on branch %q; refusing to push", branch)
	}

	aheadRaw, err := gitRunner(workDir, "rev-list", "--count", "origin/"+branch+".."+branch)
	if err != nil {
		// origin/<branch> may be unknown locally; let git push decide.
		logger.Debug("could not count commits ahead of remote branch; pushing anyway",
			"branch", branch, "err", err)
	} else if ahead, convErr := strconv.Atoi(strings.TrimSpace(aheadRaw)); convErr != nil || ahead < 1 {
		return fmt.Errorf("branch %q has no new commits ahead of origin/%s", branch, branch)
	}

	logger.Info("pushing branch updates from host", "branch", branch)
	if _, err := gitRunner(workDir, "push", "origin", branch); err != nil {
		return fmt.Errorf("git push origin %s: %w", branch, err)
	}
	return nil
}

// CommentPR posts body as a comment on the pull request prURL.
func CommentPR(repo, prURL, body string) error {
	if _, err := ghRunner("pr", "comment", prURL, "--repo", repo, "--body", body); err != nil {
		return fmt.Errorf("gh pr comment %s: %w", prURL, err)
	}
	return nil
}

// ReadyPR promotes the Draft pull request prURL to Ready for Review.
func ReadyPR(repo, prURL string) error {
	if _, err := ghRunner("pr", "ready", prURL, "--repo", repo); err != nil {
		return fmt.Errorf("gh pr ready %s: %w", prURL, err)
	}
	return nil
}

// escalationLabelColor is the color used when creating labels through
// AddPRLabel (such as needs-human-review). Red is reserved for escalation;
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
func AddPRLabel(repo, prURL, label string) error {
	return addPRLabel(repo, prURL, label, escalationLabelColor, "", slog.Default())
}

// AddAgentLabel applies the canonical agent:<provider> attribution label to
// the pull request prURL, creating the label only when it is absent. It does
// nothing when provider is empty and returns an error for providers that
// cannot form a valid label or when attaching the label fails.
func AddAgentLabel(repo, prURL, provider string, logger *slog.Logger) error {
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
	return addPRLabel(repo, prURL, label, agentLabelColor(label),
		"Pull request authored by the "+strings.TrimPrefix(label, agentLabelPrefix)+" coding agent", logger)
}

func addPRLabel(repo, prURL, label, color, description string, logger *slog.Logger) error {
	if err := ensureLabel(repo, label, color, description); err != nil {
		logger.Debug("could not ensure label exists; attempting to attach anyway",
			"label", label, "err", err)
	}
	if _, err := ghRunner("pr", "edit", prURL, "--repo", repo, "--add-label", label); err != nil {
		return fmt.Errorf("gh pr edit %s --add-label %s: %w", prURL, label, err)
	}
	return nil
}

// ensureLabel creates label in repo only when it is absent. It never passes
// --force, so an existing label (including one created concurrently between
// the lookup and the create call) is left untouched. When the lookup fails,
// a non-forced create is still attempted because it cannot modify metadata.
func ensureLabel(repo, label, color, description string) error {
	exists, lookupErr := labelExists(repo, label)
	if lookupErr == nil && exists {
		return nil
	}
	args := []string{"label", "create", label, "--repo", repo, "--color", color}
	if description != "" {
		args = append(args, "--description", description)
	}
	if _, err := ghRunner(args...); err != nil {
		if lookupErr != nil {
			return fmt.Errorf("look up label %s: %w; gh label create: %w", label, lookupErr, err)
		}
		return fmt.Errorf("gh label create %s: %w", label, err)
	}
	return nil
}

// labelExists reports whether repo already has a label named label (GitHub
// label names are case-insensitive).
func labelExists(repo, label string) (bool, error) {
	out, err := ghRunner("label", "list", "--repo", repo,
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
// round: a header with round/maxRounds, the reviewer identity, the verdict,
// the summary, and one bullet per finding as "**severity** `file:line` — comment".
func FormatReviewComment(round, maxRounds int, provider, model, verdict, summary string, findings []ReviewFinding) string {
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
