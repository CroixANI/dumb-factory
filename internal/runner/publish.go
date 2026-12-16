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
	if _, err := gitRunDir(workDir, "fetch", "origin", "main"); err != nil {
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
		b, err := gitRunDir(opts.WorkDir, "rev-parse", "--abbrev-ref", "HEAD")
		if err != nil {
			return "", fmt.Errorf("detect current branch: %w", err)
		}
		branch = b
	}
	if branch == "" || branch == "HEAD" || branch == "main" || branch == "master" {
		return "", fmt.Errorf("refusing to publish protected or detached branch %q", branch)
	}

	dirty, err := gitRunDir(opts.WorkDir, "status", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("check git status: %w", err)
	}
	if dirty != "" {
		return "", fmt.Errorf("working tree has uncommitted changes on branch %q; refusing to push", branch)
	}

	aheadRaw, err := gitRunDir(opts.WorkDir, "rev-list", "--count", "origin/main.."+branch)
	if err != nil {
		return "", fmt.Errorf("check commits ahead of origin/main on %q: %w", branch, err)
	}
	ahead, err := strconv.Atoi(strings.TrimSpace(aheadRaw))
	if err != nil || ahead < 1 {
		return "", fmt.Errorf("branch %q has no commits ahead of origin/main", branch)
	}

	logger.Info("pushing branch from host", "branch", branch, "commits_ahead", ahead)
	if _, err := gitRunDir(opts.WorkDir, "push", "-u", "origin", branch); err != nil {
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

	logger.Info("creating pull request from host",
		"repo", opts.Repo,
		"branch", branch,
		"milestone", milestone,
		"title", title,
	)
	out, err := ghRunPR(args...)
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

func lookupIssueMilestone(repo string, issueNumber int) (string, error) {
	out, err := ghRunPR("issue", "view", strconv.Itoa(issueNumber),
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
