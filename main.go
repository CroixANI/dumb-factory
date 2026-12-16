// dumb-factory: a terminal agent that finds unblocked GitHub issues,
// runs a coder (e.g. claude) on each one, then waits for the PR to merge.
//
// Wiring, signal handling, and the main loop live here.
// All domain logic is in internal/: config, github, runner.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

func main() {
	configFlag := flag.String("config", config.DefaultConfigPath, "path to config file")
	debugFlag := flag.Bool("debug", false, "enable debug logging")
	onceFlag := flag.Bool("once", false, "process at most one workable issue and exit")
	flag.Parse()

	level := slog.LevelInfo
	if *debugFlag {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfgPath := config.ExpandHome(*configFlag)

	cfg, err := config.Load(cfgPath)
	if err != nil {
		logger.Error("failed to load config", "path", cfgPath, "err", err)
		os.Exit(1)
	}
	if cfg == nil {
		cfg, err = config.RunSetup(cfgPath)
		if err != nil {
			logger.Error("setup failed", "path", cfgPath, "err", err)
			os.Exit(1)
		}
	}

	repoRoot := gitRepoRoot()

	owner, repo, found := strings.Cut(cfg.Repo, "/")
	if !found || owner == "" || repo == "" {
		logger.Error("invalid repo format; expected owner/repo", "repo", cfg.Repo)
		os.Exit(1)
	}

	pollSecs := cfg.EffectivePollInterval()
	poll := time.Duration(pollSecs) * time.Second
	logDir := cfg.EffectiveLogDir()

	logger.Info("dumb-factory started",
		"repo", cfg.Repo,
		"coder", cfg.Coder,
		"workflow_skill", cfg.WorkflowSkill,
		"repo_root", repoRoot,
		"poll_interval", poll.String(),
		"issue_label", cfg.IssueLabel,
		"log_dir", logDir,
		"once", *onceFlag,
		"debug", *debugFlag,
	)

	// --- v2: Parallel workers ---
	// To run multiple issues in parallel, replace this sequential loop with a
	// worker pool. Each worker calls runner.RunCoder on its own issue.
	// If using git worktrees, create one per slot: runner.PrepareWorktree(repoRoot, branchName)
	// and pass the worktree path as the working directory to RunCoder.
	// Config.Slots (default 1) controls the pool size.
	// See internal/runner/coder.go for RunCoder's signature.
	for {
		if ctx.Err() != nil {
			logger.Info("shutting down")
			return
		}

		issue, err := github.NextWorkableIssue(owner, repo, github.FilterOptions{
			RequiredLabel: cfg.IssueLabel,
			Logger:        logger,
		})
		if err != nil {
			logger.Error("issue fetch failed", "repo", cfg.Repo, "err", err)
			if *onceFlag || !sleepContext(ctx, poll) {
				return
			}
			continue
		}
		if issue == nil {
			logger.Info("no workable open issues", "wait", poll.String())
			if *onceFlag || !sleepContext(ctx, poll) {
				return
			}
			continue
		}

		logger.Info("picked issue",
			"issue", issue.Number,
			"title", issue.Title,
			"labels", issue.LabelNames(),
		)

		prompt, err := buildPrompt(cfg, repoRoot, issue)
		if err != nil {
			logger.Error("failed to build prompt", "issue", issue.Number, "err", err)
			if *onceFlag || !sleepContext(ctx, poll) {
				return
			}
			continue
		}

		if err := runner.SyncOriginMain(repoRoot, logger); err != nil {
			logger.Warn("failed to fetch origin/main before coder run; continuing with local refs",
				"issue", issue.Number, "err", err)
		}

		coder := &runner.SubprocessCoder{
			Binary:   cfg.Coder,
			LogDir:   logDir,
			RunLabel: fmt.Sprintf("issue-%d", issue.Number),
			Logger:   logger,
		}

		resp, err := coder.Run(ctx, prompt, repoRoot)
		if err != nil {
			logger.Error("coder run failed", "issue", issue.Number, "err", err)
			if *onceFlag || !sleepContext(ctx, poll) {
				return
			}
			continue
		}

		prURL := ""
		if resp.PRUrl != nil {
			prURL = *resp.PRUrl
		}
		branch := ""
		if resp.Branch != nil {
			branch = *resp.Branch
		}
		prTitle := ""
		if resp.PRTitle != nil {
			prTitle = *resp.PRTitle
		}
		prBody := ""
		if resp.PRBody != nil {
			prBody = *resp.PRBody
		}

		logger.Info("coder finished",
			"issue", issue.Number,
			"status", resp.Status,
			"pr_url", prURL,
			"branch", branch,
			"turns", resp.NumTurns,
			"cost_usd", resp.CostUSD,
			"duration_ms", resp.DurationMS,
			"session_id", resp.SessionID,
			"log_file", resp.LogFile,
			"summary", resp.Summary,
		)

		if resp.Status == "success" && prURL == "" {
			publishedURL, pubErr := runner.PublishPR(runner.PublishOptions{
				Repo:        cfg.Repo,
				WorkDir:     repoRoot,
				Branch:      branch,
				IssueNumber: issue.Number,
				IssueTitle:  issue.Title,
				Title:       prTitle,
				Body:        prBody,
				Summary:     resp.Summary,
				Logger:      logger,
			})
			if pubErr != nil {
				logger.Error("failed to publish PR from host", "issue", issue.Number, "branch", branch, "err", pubErr)
				if *onceFlag || !sleepContext(ctx, poll) {
					return
				}
				continue
			}
			prURL = publishedURL
			logger.Info("PR published by host", "issue", issue.Number, "pr_url", prURL, "branch", branch)
		}

		if resp.Status == "success" && prURL != "" {
			outcome := runner.WaitForMerge(ctx, prURL, poll, logger)
			logger.Info("PR wait completed", "issue", issue.Number, "pr_url", prURL, "outcome", outcome)
			if outcome == runner.PRCanceled {
				return
			}
		} else {
			logger.Warn("coder did not produce a mergeable PR; backing off before retry",
				"issue", issue.Number,
				"status", resp.Status,
				"wait", poll.String(),
			)
			if *onceFlag || !sleepContext(ctx, poll) {
				return
			}
		}

		if *onceFlag {
			logger.Info("completed single-issue run (--once); exiting")
			return
		}
	}
}

// sleepContext sleeps for d or returns false early when ctx is canceled.
func sleepContext(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// buildPrompt reads the skill file from the repo and appends issue details.
func buildPrompt(cfg *config.Config, repoRoot string, issue *github.Issue) (string, error) {
	skillPath := filepath.Join(repoRoot, cfg.WorkflowSkill)
	skill, err := os.ReadFile(skillPath)
	if err != nil {
		return "", fmt.Errorf("read skill file %s: %w", skillPath, err)
	}

	var sb strings.Builder
	sb.Write(skill)
	sb.WriteString("\n\n---\n\n")
	fmt.Fprintf(&sb, "## GitHub Issue #%d\n\n", issue.Number)
	fmt.Fprintf(&sb, "**Title:** %s\n\n", issue.Title)
	fmt.Fprintf(&sb, "**Body:**\n\n%s\n", issue.Body)
	return sb.String(), nil
}

// gitRepoRoot returns the git repo root from the current directory.
// Falls back to cwd if git is not available or the directory is not a repo.
func gitRepoRoot() string {
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	b, err := cmd.Output()
	if err != nil {
		cwd, _ := os.Getwd()
		return cwd
	}
	return strings.TrimSpace(string(b))
}
