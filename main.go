// dumb-factory: a terminal agent that finds unblocked GitHub issues,
// runs a coder (e.g. claude) on each one, then waits for the PR to merge.
//
// Wiring, signal handling, and the main loop live here.
// All domain logic is in internal/: config, github, runner.
package main

import (
	"context"
	"fmt"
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
	// Handle Ctrl+C gracefully.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigs
		fmt.Println("\nShutting down.")
		os.Exit(0)
	}()

	cfgPath := config.ExpandHome(config.DefaultConfigPath)

	cfg, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "config error: %v\n", err)
		os.Exit(1)
	}
	if cfg == nil {
		cfg, err = config.RunSetup(cfgPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "setup error: %v\n", err)
			os.Exit(1)
		}
	}

	repoRoot := gitRepoRoot()

	owner, repo, found := strings.Cut(cfg.Repo, "/")
	if !found {
		fmt.Fprintf(os.Stderr, "repo must be owner/repo, got %q\n", cfg.Repo)
		os.Exit(1)
	}

	poll := time.Duration(cfg.PollInterval) * time.Second
	coder := &runner.SubprocessCoder{Binary: cfg.Coder}

	// --- v2: Parallel workers ---
	// To run multiple issues in parallel, replace this sequential loop with a
	// worker pool. Each worker calls runner.RunCoder on its own issue.
	// If using git worktrees, create one per slot: runner.PrepareWorktree(repoRoot, branchName)
	// and pass the worktree path as the working directory to RunCoder.
	// Config.Slots (default 1) controls the pool size.
	// See internal/runner/coder.go for RunCoder's signature.
	for {
		issue, err := github.NextWorkableIssue(owner, repo)
		if err != nil {
			fmt.Fprintf(os.Stderr, "issue fetch error: %v\n", err)
			time.Sleep(poll)
			continue
		}
		if issue == nil {
			fmt.Printf("[%s] No unblocked open issues. Waiting %ds…\n",
				timestamp(), cfg.PollInterval)
			time.Sleep(poll)
			continue
		}

		fmt.Printf("[%s] Issue #%d: %s\n", timestamp(), issue.Number, issue.Title)

		prompt, err := buildPrompt(cfg, repoRoot, issue)
		if err != nil {
			fmt.Fprintf(os.Stderr, "prompt error: %v\n", err)
			time.Sleep(poll)
			continue
		}

		fmt.Printf("[%s] Running %s on issue #%d…\n", timestamp(), cfg.Coder, issue.Number)
		resp, err := coder.Run(context.Background(), prompt, repoRoot)
		if err != nil {
			fmt.Fprintf(os.Stderr, "coder error: %v\n", err)
			time.Sleep(poll)
			continue
		}

		fmt.Printf("[%s] Coder finished: status=%s summary=%s\n",
			timestamp(), resp.Status, resp.Summary)

		if resp.Status == "success" && resp.PRUrl != nil && *resp.PRUrl != "" {
			fmt.Printf("[%s] PR created: %s\n", timestamp(), *resp.PRUrl)
			runner.WaitForMerge(*resp.PRUrl, poll)
			fmt.Printf("[%s] PR merged. Moving to next issue.\n", timestamp())
		} else {
			fmt.Printf("[%s] Coder reported %s. Moving to next issue.\n",
				timestamp(), resp.Status)
		}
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

// timestamp returns a short HH:MM:SS string.
func timestamp() string {
	return time.Now().Format("15:04:05")
}
