package git

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
)

var ErrUnsafeResolution = errors.New("unsafe conflict resolution")

func (c Checker) VerifyConflictResolution(ctx context.Context, workDir, oldHead, base, newHead string) error {
	for _, sha := range []string{oldHead, base, newHead} {
		if !IsCommitID(sha) {
			return fmt.Errorf("verify resolution: invalid commit id %q", sha)
		}
	}
	if newHead == oldHead {
		return fmt.Errorf("%w: the branch head did not change", ErrUnsafeResolution)
	}
	for _, anc := range []struct{ name, sha string }{{"previous head", oldHead}, {"origin/main", base}} {
		ok, err := c.IsAncestor(ctx, workDir, anc.sha, newHead)
		if err != nil {
			return fmt.Errorf("verify resolution: %w", err)
		}
		if !ok {
			return fmt.Errorf("%w: new head %s does not contain the %s %s", ErrUnsafeResolution, newHead, anc.name, anc.sha)
		}
	}
	conflict, err := c.mergeTreeConflicts(ctx, workDir, base, newHead)
	if err != nil {
		return fmt.Errorf("verify resolution: %w", err)
	}
	if conflict {
		return fmt.Errorf("%w: new head still conflicts with origin/main", ErrUnsafeResolution)
	}
	diff, err := c.run(ctx, workDir, "diff", "--no-color", "--no-ext-diff", "-U0", base, newHead, "--")
	if err != nil {
		return fmt.Errorf("verify resolution: git diff: %w", err)
	}
	if files := conflictMarkerFiles(diff); len(files) > 0 {
		return fmt.Errorf("%w: conflict markers remain in %s", ErrUnsafeResolution, strings.Join(files, ", "))
	}
	return c.verifyTaskCompletions(ctx, workDir, oldHead, base, newHead)
}

func conflictMarkerFiles(diff string) []string {
	var files []string
	seen := map[string]bool{}
	file := ""
	sc := bufio.NewScanner(strings.NewReader(diff))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if name, ok := strings.CutPrefix(line, "+++ "); ok {
			file = strings.TrimPrefix(name, "b/")
			continue
		}
		added, ok := strings.CutPrefix(line, "+")
		if !ok {
			continue
		}
		for _, marker := range []string{"<<<<<<< ", ">>>>>>> ", "||||||| "} {
			if strings.HasPrefix(added, marker) || added == strings.TrimSpace(marker) {
				if !seen[file] {
					seen[file] = true
					files = append(files, file)
				}
				break
			}
		}
	}
	return files
}

var completedTaskRe = regexp.MustCompile(`^\s*[-*]\s+\[[xX]\]\s+(.+?)\s*$`)

func isTasksFile(p string) bool {
	return strings.HasPrefix(p, "openspec/") && path.Base(p) == "tasks.md"
}

func (c Checker) verifyTaskCompletions(ctx context.Context, workDir, oldHead, base, newHead string) error {
	lost := map[string]bool{}
	for _, side := range []string{oldHead, base} {
		out, err := c.run(ctx, workDir, "diff", "--no-color", "--no-renames", "--name-only", "-z", side, newHead, "--")
		if err != nil {
			return fmt.Errorf("verify resolution: git diff --name-only: %w", err)
		}
		paths := strings.Split(out, "\x00")
		for _, p := range paths {
			if !isTasksFile(p) {
				continue
			}
			before, _, err := c.showFile(ctx, workDir, side, p)
			if err != nil {
				return err
			}
			resolved, exists, err := c.showFile(ctx, workDir, newHead, p)
			if err != nil {
				return err
			}
			completed := completedTasks(before)
			if !exists && len(completed) > 0 {
				resolved, err = c.archivedChecklist(ctx, workDir, side, newHead, p, paths)
				if err != nil {
					return err
				}
			}
			kept := completedTasks(resolved)
			for task := range completed {
				if !kept[task] {
					lost[p+": "+task] = true
				}
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("verify resolution: %w", err)
	}
	if len(lost) > 0 {
		return fmt.Errorf("%w: task completions lost: %s", ErrUnsafeResolution, strings.Join(sortedSet(lost), "; "))
	}
	return nil
}

const changesDir = "openspec/changes/"
const archiveDir = changesDir + "archive/"

var archiveDatePrefix = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}-`)

func (c Checker) archivedChecklist(ctx context.Context, workDir, parent, newHead, source string, changedPaths []string) (string, error) {
	relative, active := strings.CutPrefix(source, changesDir)
	name, file, _ := strings.Cut(relative, "/")
	if !active || name == "archive" || file != "tasks.md" {
		return "", nil
	}
	entry, err := c.treeEntryMode(ctx, workDir, newHead, changesDir+name)
	if err != nil || entry != "" {
		return "", err
	}

	var destination string
	for _, p := range changedPaths {
		relative, archived := strings.CutPrefix(p, archiveDir)
		dir, file, _ := strings.Cut(relative, "/")
		date := archiveDatePrefix.FindString(dir)
		if !archived || file != "tasks.md" || date == "" || (dir != name && dir[len(date):] != name) {
			continue
		}
		entry, err := c.treeEntryMode(ctx, workDir, parent, archiveDir+dir)
		if err != nil {
			return "", err
		}
		if entry != "" {
			continue
		}
		if destination != "" {
			return "", fmt.Errorf("%w: multiple archive destinations for %s", ErrUnsafeResolution, source)
		}
		destination = p
	}
	if destination == "" {
		return "", nil
	}
	content, _, err := c.showFile(ctx, workDir, newHead, destination)
	return content, err
}

func completedTasks(content string) map[string]bool {
	completed := map[string]bool{}
	for _, line := range strings.Split(content, "\n") {
		if m := completedTaskRe.FindStringSubmatch(line); m != nil {
			completed[m[1]] = true
		}
	}
	return completed
}

func (c Checker) treeEntryMode(ctx context.Context, workDir, rev, p string) (string, error) {
	out, err := c.run(ctx, workDir, "--literal-pathspecs", "ls-tree", "-z", "--format=%(objectmode)", rev, "--", p)
	if cerr := ctx.Err(); cerr != nil {
		return "", fmt.Errorf("verify resolution: %w", cerr)
	}
	if err != nil {
		return "", fmt.Errorf("verify resolution: git ls-tree %s:%s: %w", rev, p, err)
	}
	return out, nil
}

func (c Checker) showFile(ctx context.Context, workDir, rev, p string) (string, bool, error) {
	mode, err := c.treeEntryMode(ctx, workDir, rev, p)
	if err != nil || mode == "" {
		return "", false, err
	}
	if mode != "100644\x00" && mode != "100755\x00" {
		return "", false, fmt.Errorf("%w: expected a regular checklist file at %s:%s", ErrUnsafeResolution, rev, p)
	}
	out, err := c.run(ctx, workDir, "show", rev+":"+p)
	if cerr := ctx.Err(); cerr != nil {
		return "", false, fmt.Errorf("verify resolution: %w", cerr)
	}
	if err != nil {
		return "", false, fmt.Errorf("verify resolution: git show %s:%s: %w", rev, p, err)
	}
	return out, true, nil
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
