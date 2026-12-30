package delivery

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/prompts"
)

const maxAgyReviewBytes = 1 << 20

var reviewSpecPath = regexp.MustCompile(`\bopenspec/(?:changes/[a-zA-Z0-9_-]+/(?:proposal|design|tasks|specs/[a-zA-Z0-9_-]+/spec)|specs/[a-zA-Z0-9_-]+/spec)\.md\b`)

type reviewEvidence struct {
	strings.Builder
	overflow bool
}

func (b *reviewEvidence) Write(p []byte) (int, error) {
	if len(p) > maxAgyReviewBytes-b.Len() {
		b.overflow = true
		return 0, errors.New("review evidence too large")
	}
	return b.Builder.Write(p)
}

func agyReviewPrompt(ctx context.Context, dir, prompt, body string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var b reviewEvidence
	b.WriteString(prompts.AGYStart(prompt))
	git := func(label string, args ...string) error {
		fmt.Fprintf(&b.Builder, "\n\n## %s\n", label)
		before := b.Len()
		if err := runReviewGit(ctx, dir, &b, args...); err != nil {
			if b.overflow {
				return fmt.Errorf("agy review context exceeds %d bytes", maxAgyReviewBytes)
			}
			return fmt.Errorf("collect %s: %w", label, err)
		}
		if args[0] == "diff" {
			patch := b.String()[before:]
			if patch == "" || strings.Contains(patch, "\nBinary files ") {
				return errors.New("agy review requires a nonempty text diff")
			}
		}
		return nil
	}
	if err := git("Worktree status", "--no-optional-locks", "status", "--short", "--branch"); err != nil {
		return "", err
	}
	if err := git("Commits", "log", "--oneline", "origin/main..HEAD"); err != nil {
		return "", err
	}
	if err := git("Merge commits", "log", "--merges", "--format=%H%n%B", "origin/main..HEAD"); err != nil {
		return "", err
	}
	var paths []string
	for _, rules := range []string{"AGENTS.md", "openspec/config.yaml"} {
		tracked, err := reviewTracks(ctx, dir, rules)
		if err != nil {
			return "", err
		}
		if tracked {
			paths = append(paths, rules)
		}
	}
	paths = append(paths, reviewSpecPath.FindAllString(body, -1)...)
	seen := map[string]bool{}
	for _, path := range paths {
		if seen[path] {
			continue
		}
		seen[path] = true
		if err := git(path, "show", "HEAD:"+path); err != nil {
			return "", err
		}
	}
	if err := git("Full diff", "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "origin/main...HEAD", "--"); err != nil {
		return "", err
	}
	b.WriteString(prompts.AGYEnd())
	if b.Len() > maxAgyReviewBytes {
		return "", fmt.Errorf("agy review context exceeds %d bytes", maxAgyReviewBytes)
	}
	result := b.String()
	if !utf8.ValidString(result) || strings.ContainsRune(result, 0) {
		return "", errors.New("agy review context is not valid UTF-8 text")
	}
	return result, nil
}

func runReviewGit(ctx context.Context, dir string, stdout io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	cmd.Stdout = stdout
	cmd.WaitDelay = 2 * time.Second
	return hostcmd.NewProcessTree(cmd).Run()
}

func reviewTracks(ctx context.Context, dir, path string) (bool, error) {
	var out strings.Builder
	if err := runReviewGit(ctx, dir, &out, "ls-tree", "--full-tree", "--name-only", "-z", "HEAD", "--", path); err != nil {
		return false, fmt.Errorf("check tracked %s: %w", path, err)
	}
	return out.String() == path+"\x00", nil
}
