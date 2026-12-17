package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// originMainRef is the refreshed remote-tracking base every merge check uses.
const originMainRef = "refs/remotes/origin/main"

// MergeCheck is the result of a non-mutating three-way merge of one exact
// candidate commit with one exact base commit.
type MergeCheck struct {
	// BaseSHA is the origin/main commit the candidate was checked against.
	BaseSHA string
	// HeadSHA is the candidate commit.
	HeadSHA string
	// Conflict reports that merging HeadSHA into BaseSHA conflicts. A clean
	// result may still be behind BaseSHA; that alone is not a conflict.
	Conflict bool
}

// ErrMergeCheck marks a merge check that could not produce a result (a failed
// git command, missing ref or unsupported git version). It is never a
// conflict and must not trigger a repair.
var ErrMergeCheck = errors.New("merge check failed")

// CheckMerge resolves origin/main and headRef in workDir to commits and runs
// git merge-tree --write-tree on that exact pair without touching the index,
// the working tree or any ref. Callers refresh origin/main first (see
// SyncOriginMain). Failures wrap ErrMergeCheck and are distinct from
// conflicts.
func CheckMerge(ctx context.Context, workDir, headRef string) (MergeCheck, error) {
	base, err := resolveCommit(ctx, workDir, originMainRef)
	if err != nil {
		return MergeCheck{}, fmt.Errorf("%w: resolve origin/main: %w", ErrMergeCheck, err)
	}
	head, err := resolveCommit(ctx, workDir, headRef)
	if err != nil {
		return MergeCheck{}, fmt.Errorf("%w: resolve %s: %w", ErrMergeCheck, headRef, err)
	}
	conflict, err := mergeTreeConflicts(ctx, workDir, base, head)
	if err != nil {
		return MergeCheck{}, err
	}
	return MergeCheck{BaseSHA: base, HeadSHA: head, Conflict: conflict}, nil
}

// mergeTreeConflicts runs git merge-tree --write-tree for base and head and
// reports whether the merge conflicts. Exit status 1 means conflicts; any
// other failure wraps ErrMergeCheck.
func mergeTreeConflicts(ctx context.Context, workDir, base, head string) (bool, error) {
	_, err := gitRunner(ctx, workDir, "merge-tree", "--write-tree", "--no-messages", "--name-only", base, head)
	if err == nil {
		return false, nil
	}
	if ctx.Err() != nil {
		return false, fmt.Errorf("%w: %w", ErrMergeCheck, ctx.Err())
	}
	if conflictExit(err) {
		return true, nil
	}
	return false, fmt.Errorf("%w: git merge-tree: %w", ErrMergeCheck, err)
}

// conflictExit reports whether err is git merge-tree's "conflicts" exit
// status. It is a variable so tests with fake runners can script it.
var conflictExit = func(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 1
}

// resolveCommit returns the full commit id of rev in workDir.
func resolveCommit(ctx context.Context, workDir, rev string) (string, error) {
	out, err := gitRunner(ctx, workDir, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(out)
	if !shaRe.MatchString(sha) {
		return "", fmt.Errorf("unexpected commit id %q for %s", sha, rev)
	}
	return sha, nil
}

// isAncestor reports whether ancestor is reachable from descendant.
func isAncestor(ctx context.Context, workDir, ancestor, descendant string) (bool, error) {
	_, err := gitRunner(ctx, workDir, "merge-base", "--is-ancestor", ancestor, descendant)
	if err == nil {
		return true, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if conflictExit(err) { // exit status 1: not an ancestor
		return false, nil
	}
	return false, fmt.Errorf("git merge-base --is-ancestor: %w", err)
}

// ErrUnsafeResolution marks a conflict resolution the host refuses to publish
// (rewritten history, missing base, leftover markers or lost task
// completions). It requires human judgment rather than another retry.
var ErrUnsafeResolution = errors.New("unsafe conflict resolution")

// VerifyConflictResolution checks a coder's local integration of base into
// the branch before the host pushes it. newHead must descend from oldHead (so
// a normal push fast-forwards) and from base, it must merge cleanly with
// base, the changes it would add to base must not contain conflict markers,
// and every OpenSpec task completion present in oldHead or base must still be
// complete in newHead. Rejections wrap ErrUnsafeResolution.
func VerifyConflictResolution(ctx context.Context, workDir, oldHead, base, newHead string) error {
	for _, sha := range []string{oldHead, base, newHead} {
		if !shaRe.MatchString(sha) {
			return fmt.Errorf("verify resolution: invalid commit id %q", sha)
		}
	}
	if newHead == oldHead {
		return fmt.Errorf("%w: the branch head did not change", ErrUnsafeResolution)
	}
	for _, anc := range []struct{ name, sha string }{{"previous head", oldHead}, {"origin/main", base}} {
		ok, err := isAncestor(ctx, workDir, anc.sha, newHead)
		if err != nil {
			return fmt.Errorf("verify resolution: %w", err)
		}
		if !ok {
			return fmt.Errorf("%w: new head %s does not contain the %s %s", ErrUnsafeResolution, newHead, anc.name, anc.sha)
		}
	}
	conflict, err := mergeTreeConflicts(ctx, workDir, base, newHead)
	if err != nil {
		return fmt.Errorf("verify resolution: %w", err)
	}
	if conflict {
		return fmt.Errorf("%w: new head still conflicts with origin/main", ErrUnsafeResolution)
	}
	diff, err := gitRunner(ctx, workDir, "diff", "--no-color", "--no-ext-diff", "-U0", base, newHead, "--")
	if err != nil {
		return fmt.Errorf("verify resolution: git diff: %w", err)
	}
	if files := conflictMarkerFiles(diff); len(files) > 0 {
		return fmt.Errorf("%w: conflict markers remain in %s", ErrUnsafeResolution, strings.Join(files, ", "))
	}
	return verifyTaskCompletions(ctx, workDir, oldHead, base, newHead)
}

// conflictMarkerFiles returns the files whose added lines in a -U0 diff start
// with a merge conflict marker.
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

// taskLineRe matches a markdown checklist item: indentation, bullet, box and
// text.
var taskLineRe = regexp.MustCompile(`^\s*[-*]\s+\[([ xX])\]\s+(.+?)\s*$`)

// isTasksFile reports whether p is an OpenSpec tasks checklist.
func isTasksFile(p string) bool {
	return strings.HasPrefix(p, "openspec/") && path.Base(p) == "tasks.md"
}

// verifyTaskCompletions checks that every OpenSpec task completed in oldHead
// or base is still completed in newHead, so a resolution of the adjacent
// checkbox conflict (one side completes 1.1, the other 1.2) keeps both.
func verifyTaskCompletions(ctx context.Context, workDir, oldHead, base, newHead string) error {
	mergeBase, err := gitRunner(ctx, workDir, "merge-base", oldHead, base)
	if err != nil {
		return fmt.Errorf("verify resolution: git merge-base: %w", err)
	}
	mergeBase = strings.TrimSpace(mergeBase)
	paths := map[string]bool{}
	for _, side := range []string{oldHead, base} {
		out, err := gitRunner(ctx, workDir, "diff", "--no-color", "--no-renames", "--name-only", mergeBase, side, "--")
		if err != nil {
			return fmt.Errorf("verify resolution: git diff --name-only: %w", err)
		}
		for _, p := range strings.Split(out, "\n") {
			if p = strings.TrimSpace(p); isTasksFile(p) {
				paths[p] = true
			}
		}
	}
	var lost []string
	for _, p := range sortedSet(paths) {
		resolved, ok, err := showFile(ctx, workDir, newHead, p)
		if err != nil {
			return err
		}
		if !ok {
			continue // removed or moved (for example archived) by the merge
		}
		state := taskStates(resolved)
		for _, side := range []string{oldHead, base} {
			content, ok, err := showFile(ctx, workDir, side, p)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			for task, st := range taskStates(content) {
				if st == taskDone && state[task] == taskOpen {
					lost = append(lost, p+": "+task)
				}
			}
		}
	}
	if len(lost) > 0 {
		return fmt.Errorf("%w: task completions lost: %s", ErrUnsafeResolution, strings.Join(dedupe(lost), "; "))
	}
	return nil
}

// Task checkbox states returned by taskStates for a resolved file.
const (
	_ = iota // the zero value means "no such task"
	taskOpen
	taskDone
)

// taskStates maps each checklist item text of content to taskOpen or
// taskDone. A completed duplicate wins.
func taskStates(content string) map[string]int {
	states := map[string]int{}
	for _, line := range strings.Split(content, "\n") {
		m := taskLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		st := taskOpen
		if m[1] != " " {
			st = taskDone
		}
		if st > states[m[2]] {
			states[m[2]] = st
		}
	}
	return states
}

// showFile returns the content of p at rev, or ok=false when p is absent. It
// returns ctx's error when ctx was canceled, so cancellation is never
// mistaken for an absent file.
func showFile(ctx context.Context, workDir, rev, p string) (string, bool, error) {
	out, err := gitRunner(ctx, workDir, "show", rev+":"+p)
	if cerr := ctx.Err(); cerr != nil {
		return "", false, fmt.Errorf("verify resolution: %w", cerr)
	}
	if err != nil {
		return "", false, nil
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

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// Mergeability values reported by GitHub for a pull request.
const (
	MergeableClean       = "MERGEABLE"
	MergeableConflicting = "CONFLICTING"
	MergeableUnknown     = "UNKNOWN"
)

// PRSnapshot is one consistent read of a pull request's state, head, base and
// mergeability.
type PRSnapshot struct {
	// URL is the PR URL.
	URL string
	// Number is the PR number.
	Number int
	// State is OPEN, CLOSED or MERGED.
	State string
	// Merged reports a non-empty mergedAt.
	Merged bool
	// IsDraft reports whether the PR is a Draft.
	IsDraft bool
	// SameRepo reports that the head branch lives in the configured repository.
	SameRepo bool
	// BaseRefName is the PR base branch.
	BaseRefName string
	// HeadRefName is the PR head branch.
	HeadRefName string
	// HeadSHA is the PR head commit.
	HeadSHA string
	// Mergeable is MERGEABLE, CONFLICTING or UNKNOWN.
	Mergeable string
	// MergeStateStatus is GitHub's merge state (for example BEHIND or DIRTY).
	MergeStateStatus string
	// Labels are the PR label names.
	Labels []string
}

// IsMerged reports whether the PR was merged.
func (s PRSnapshot) IsMerged() bool {
	return s.Merged || strings.EqualFold(s.State, "MERGED")
}

// IsClosed reports whether the PR was closed without merge.
func (s PRSnapshot) IsClosed() bool {
	return !s.IsMerged() && strings.EqualFold(s.State, "CLOSED")
}

// Conflicting reports that GitHub found merge conflicts with the base.
func (s PRSnapshot) Conflicting() bool {
	return strings.EqualFold(s.Mergeable, MergeableConflicting)
}

// MergeableKnown reports that GitHub computed a definite mergeability.
func (s PRSnapshot) MergeableKnown() bool {
	return strings.EqualFold(s.Mergeable, MergeableClean) || s.Conflicting()
}

// HasLabel reports whether the PR carries label (case-insensitive).
func (s PRSnapshot) HasLabel(label string) bool {
	for _, l := range s.Labels {
		if strings.EqualFold(l, label) {
			return true
		}
	}
	return false
}

// prSnapshotFields are the gh pr view JSON fields read by FetchPRSnapshot.
const prSnapshotFields = "number,url,state,mergedAt,isDraft,isCrossRepository,baseRefName,headRefName,headRefOid," +
	"headRepository,headRepositoryOwner,mergeable,mergeStateStatus,labels"

// FetchPRSnapshot reads the state, head, base, mergeability and labels of the
// pull request prURL in repo with a single gh call. It only reads.
func FetchPRSnapshot(ctx context.Context, repo, prURL string) (PRSnapshot, error) {
	prRepo, number, err := ParsePRURL(prURL)
	if err != nil {
		return PRSnapshot{}, err
	}
	if !strings.EqualFold(prRepo, repo) {
		return PRSnapshot{}, fmt.Errorf("PR %s belongs to %s, not configured repository %s", prURL, prRepo, repo)
	}
	out, err := ghRunner(ctx, "pr", "view", strconv.Itoa(number), "--repo", repo, "--json", prSnapshotFields)
	if err != nil {
		return PRSnapshot{}, fmt.Errorf("gh pr view %s: %w", prURL, err)
	}
	return parsePRSnapshot(out, repo, prURL, number)
}

func parsePRSnapshot(raw, repo, prURL string, number int) (PRSnapshot, error) {
	var v struct {
		Number            int    `json:"number"`
		URL               string `json:"url"`
		State             string `json:"state"`
		MergedAt          string `json:"mergedAt"`
		IsDraft           bool   `json:"isDraft"`
		IsCrossRepository *bool  `json:"isCrossRepository"`
		BaseRefName       string `json:"baseRefName"`
		HeadRefName       string `json:"headRefName"`
		HeadRefOid        string `json:"headRefOid"`
		HeadRepository    *struct {
			Name string `json:"name"`
		} `json:"headRepository"`
		HeadRepositoryOwner *struct {
			Login string `json:"login"`
		} `json:"headRepositoryOwner"`
		Mergeable        string `json:"mergeable"`
		MergeStateStatus string `json:"mergeStateStatus"`
		Labels           []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return PRSnapshot{}, fmt.Errorf("decode gh pr view %s: %w", prURL, err)
	}
	if v.Number != number {
		return PRSnapshot{}, fmt.Errorf("PR %s: GitHub returned PR #%d", prURL, v.Number)
	}
	if strings.TrimSpace(v.State) == "" {
		return PRSnapshot{}, fmt.Errorf("PR %s: state missing", prURL)
	}
	s := PRSnapshot{
		URL:              prURL,
		Number:           v.Number,
		State:            strings.ToUpper(strings.TrimSpace(v.State)),
		Merged:           strings.TrimSpace(v.MergedAt) != "",
		IsDraft:          v.IsDraft,
		BaseRefName:      v.BaseRefName,
		HeadRefName:      v.HeadRefName,
		HeadSHA:          strings.ToLower(strings.TrimSpace(v.HeadRefOid)),
		Mergeable:        strings.ToUpper(strings.TrimSpace(v.Mergeable)),
		MergeStateStatus: strings.ToUpper(strings.TrimSpace(v.MergeStateStatus)),
	}
	s.SameRepo = v.IsCrossRepository != nil && !*v.IsCrossRepository &&
		v.HeadRepository != nil && v.HeadRepositoryOwner != nil &&
		strings.EqualFold(v.HeadRepositoryOwner.Login+"/"+v.HeadRepository.Name, repo)
	for _, l := range v.Labels {
		s.Labels = append(s.Labels, l.Name)
	}
	return s, nil
}

// DraftPR returns the Ready pull request prURL to Draft.
func DraftPR(ctx context.Context, repo, prURL string) error {
	if _, err := ghRunner(ctx, "pr", "ready", prURL, "--repo", repo, "--undo"); err != nil {
		return fmt.Errorf("gh pr ready --undo %s: %w", prURL, err)
	}
	return nil
}
