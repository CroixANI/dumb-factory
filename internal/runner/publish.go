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

// AddPRLabel applies label to the pull request prURL. It first creates (or
// updates) the label in repo on a best-effort basis, ignoring errors, so the
// subsequent edit does not fail when the label does not exist yet.
func AddPRLabel(repo, prURL, label string) error {
	_, _ = ghRunner("label", "create", label, "--repo", repo, "--color", "d93f0b", "--force")
	if _, err := ghRunner("pr", "edit", prURL, "--repo", repo, "--add-label", label); err != nil {
		return fmt.Errorf("gh pr edit %s --add-label %s: %w", prURL, label, err)
	}
	return nil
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
