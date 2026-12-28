package delivery

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/store"
)

const maxACPAssignment = 16 << 10

var acpInstructions = prompts.ACPInstructions(
	acp.DiffCommand("MERGE_BASE", "HEAD_SHA", "PATH"),
	acp.ShowCommand("HEAD_SHA", "PATH"),
)

type acpInventory struct {
	base, mergeBase, head string
	dir, repo, branch     string
	issue, round          int
	required              map[acp.Read]string
}

func (i *acpInventory) RequiredReads() []acp.Read {
	reads := make([]acp.Read, 0, len(i.required))
	for r := range i.required {
		reads = append(reads, r)
	}
	return reads
}

func (i *acpInventory) MatchesOutput(ctx context.Context, r acp.Read, observed string) bool {
	if _, required := i.required[r]; !required || strings.ContainsRune(observed, 0) {
		return false
	}
	args := []string{"cat-file", "blob", r.To + ":" + r.Path}
	if r.From != "" {
		if !strings.Contains(observed, "\n@@ ") {
			return false
		}
		args = []string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=all", r.From, r.To, "--", r.Path}
	}
	expected, err := acpGitOutput(ctx, i.dir, args...)
	return err == nil && observed == expected
}

func (i *acpInventory) Verify(ctx context.Context, scope store.AttemptScope, turn acp.Attempt) error {
	if scope.Base != i.base || scope.Head != i.head || scope.Repository != i.repo || scope.Issue != i.issue ||
		scope.Round != i.round || turn.Dir != i.dir || turn.Head != i.head || turn.MergeBase != i.mergeBase {
		return errors.New("ACP review inventory does not match attempt")
	}
	return i.verify(ctx)
}

const reviewBaseRef = "refs/remotes/origin/main"

func (i *acpInventory) verify(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	checker := acpChecker()
	co, err := checker.VerifyCheckout(ctx, i.dir, i.repo, i.branch)
	if err != nil {
		return err
	}
	base, err := checker.ResolveCommit(ctx, i.dir, reviewBaseRef)
	if err != nil {
		return err
	}
	if co.HeadSHA != i.head || base != i.base {
		return errors.New("ACP review revision changed")
	}
	return nil
}

func acpChecker() git.Checker {
	return git.NewChecker(func(ctx context.Context, dir string, args ...string) (string, error) {
		out, err := acpGitOutput(ctx, dir, args...)
		return strings.TrimSpace(out), err
	})
}

func acpGitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "--no-lazy-fetch", "--literal-pathspecs", "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "status.showUntrackedFiles=all"}, args...)...)
	cmd.Dir = dir
	cmd.WaitDelay = 2 * time.Second
	var b reviewEvidence
	cmd.Stdout = &b
	if err := hostcmd.NewProcessTree(cmd).Run(); err != nil {
		return "", fmt.Errorf("read pinned ACP Git output: %w", err)
	}
	return b.String(), nil
}

func safeReviewPath(name string) bool {
	if !fs.ValidPath(name) || name == "." || !filepath.IsLocal(name) || strings.ContainsAny(name, "\\:") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return false
	}
	for _, part := range strings.Split(strings.ToLower(name), "/") {
		if part == ".git" || strings.HasPrefix(part, ".env") || part == ".ssh" || strings.HasSuffix(part, ".pem") || strings.HasSuffix(part, ".key") {
			return false
		}
	}
	return true
}

func regularBlob(mode string) bool { return mode == "100644" || mode == "100755" }

func (i *acpInventory) changes(ctx context.Context, dir string) error {
	raw, err := acpGitOutput(ctx, dir, "diff", "--raw", "-z", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=none", i.mergeBase, i.head, "--")
	if err != nil {
		return err
	}
	if raw == "" {
		return errors.New("empty ACP change inventory")
	}
	for raw != "" {
		header, rest, ok := strings.Cut(raw, "\x00")
		name, next, terminated := strings.Cut(rest, "\x00")
		fields := strings.Fields(strings.TrimPrefix(header, ":"))
		if !ok || !terminated || len(fields) != 5 || !safeReviewPath(name) {
			return errors.New("invalid or unsafe ACP change inventory")
		}
		for _, mode := range fields[:2] {
			if mode != "000000" && !regularBlob(mode) {
				return errors.New("ACP review needs regular files")
			}
		}
		i.required[acp.Read{From: i.mergeBase, To: i.head, Path: name}] = fields[4]
		raw = next
	}
	return nil
}

func (i *acpInventory) documents(ctx context.Context, dir string, paths []string) error {
	for _, name := range paths {
		if !safeReviewPath(name) {
			return errors.New("unsafe ACP document path")
		}
	}
	out, err := acpGitOutput(ctx, dir, append([]string{"ls-tree", "-z", i.head, "--"}, paths...)...)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(strings.TrimSuffix(out, "\x00"), "\x00") {
		meta, name, ok := strings.Cut(line, "\t")
		fields := strings.Fields(meta)
		if !ok || !safeReviewPath(name) || len(fields) != 3 || !regularBlob(fields[0]) || fields[1] != "blob" {
			return errors.New("ACP requirements must be tracked regular files")
		}
		i.required[acp.Read{To: i.head, Path: name}] = "blob"
	}
	for _, name := range paths {
		if _, ok := i.required[acp.Read{To: i.head, Path: name}]; !ok {
			return fmt.Errorf("missing required document %q", name)
		}
	}
	return nil
}

func (a reviewAssignment) prepareACP(ctx context.Context) (preparedReview, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	repo, pr, err := github.ParsePRURL(a.prURL)
	if err != nil {
		return preparedReview{}, err
	}
	if a.issue == nil || a.issue.Number <= 0 || a.branch == "" || a.workDir == "" || a.round <= 0 || a.maxRounds < a.round || !git.IsFullCommitSHA(a.head) {
		return preparedReview{}, errors.New("missing ACP review identity")
	}
	i := &acpInventory{head: strings.ToLower(a.head), dir: a.workDir, repo: repo, branch: a.branch, issue: a.issue.Number, round: a.round, required: make(map[acp.Read]string)}
	i.base, err = acpChecker().ResolveCommit(ctx, a.workDir, reviewBaseRef)
	if err != nil {
		return preparedReview{}, err
	}
	if err = i.verify(ctx); err != nil {
		return preparedReview{}, err
	}
	merge, err := acpGitOutput(ctx, a.workDir, "merge-base", "--all", i.base, i.head)
	if err != nil {
		return preparedReview{}, err
	}
	i.mergeBase = strings.TrimSpace(merge)
	if !git.IsCommitID(i.mergeBase) {
		return preparedReview{}, errors.New("missing unique ACP merge base")
	}
	if err = i.changes(ctx, a.workDir); err != nil {
		return preparedReview{}, err
	}

	paths := []string{"AGENTS.md", "openspec/config.yaml"}
	seen := make(map[string]bool, len(paths))
	for _, name := range paths {
		seen[name] = true
	}
	for _, p := range reviewSpecPath.FindAllString(a.issue.Body, -1) {
		if !seen[p] {
			paths = append(paths, p)
			seen[p] = true
		}
	}
	changed := make([]string, 0, len(i.required))
	for r := range i.required {
		changed = append(changed, r.Path)
	}
	sort.Strings(changed)
	assignment := prompts.ACPReview{Repo: repo, PR: pr, Issue: a.issue.Number, Branch: a.branch, Round: a.round, MaxRounds: a.maxRounds,
		Base: i.base, MergeBase: i.mergeBase, Head: i.head, Changed: strings.Join(changed, "\n"), Documents: strings.Join(paths, "\n"), Criteria: strings.TrimSpace(acpCriteria(a.issue.Body)),
		Instructions: acpInstructions}
	prompt := assignment.Render()
	if len(prompt) > maxACPAssignment {
		assignment.ListCommand = acp.ListChangesCommand(i.mergeBase, i.head)
		prompt = assignment.Render()
	}
	if len(prompt) > maxACPAssignment || !utf8.ValidString(prompt) || strings.ContainsRune(prompt, 0) {
		return preparedReview{}, errors.New("ACP requirements exceed assignment budget or contain invalid text")
	}
	if err = i.documents(ctx, a.workDir, paths); err != nil {
		return preparedReview{}, err
	}
	if err = i.verify(ctx); err != nil {
		return preparedReview{}, err
	}
	return preparedReview{prompt: prompt, inventory: i}, nil
}

func acpCriteria(body string) string {
	lines := strings.Split(body, "\n")
	start, level := -1, 0
	var fence string
	for index, line := range lines {
		trimmed := strings.TrimLeft(line, " ")
		if len(line)-len(trimmed) <= 3 && trimmed != "" && (trimmed[0] == '`' || trimmed[0] == '~') {
			end := strings.TrimLeft(trimmed, trimmed[:1])
			marker := trimmed[:len(trimmed)-len(end)]
			if fence == "" && len(marker) >= 3 && (marker[0] == '~' || !strings.Contains(end, "`")) {
				fence = marker
			} else if fence != "" && strings.HasPrefix(marker, fence) && strings.TrimSpace(end) == "" {
				fence = ""
			}
			continue
		}
		if fence != "" {
			continue
		}
		title := strings.TrimLeft(line, "#")
		depth := len(line) - len(title)
		if depth == 0 {
			continue
		}
		if start < 0 && strings.EqualFold(strings.TrimSpace(title), "Acceptance Criteria") {
			start, level = index+1, depth
		} else if start >= 0 && depth <= level && strings.HasPrefix(title, " ") {
			return strings.Join(lines[start:index], "\n")
		}
	}
	if start >= 0 {
		return strings.Join(lines[start:], "\n")
	}
	return body
}
