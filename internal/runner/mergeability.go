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
// and OpenSpec task completions must survive from both parents, including
// when an active checklist moves to the archive. Rejections wrap
// ErrUnsafeResolution.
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

// completedTaskRe captures the text of a checked Markdown checklist item.
var completedTaskRe = regexp.MustCompile(`^\s*[-*]\s+\[[xX]\]\s+(.+?)\s*$`)

// isTasksFile reports whether p is an OpenSpec tasks checklist.
func isTasksFile(p string) bool {
	return strings.HasPrefix(p, "openspec/") && path.Base(p) == "tasks.md"
}

// verifyTaskCompletions compares the resolution to each parent. This also
// checks files changed only during the repair.
func verifyTaskCompletions(ctx context.Context, workDir, oldHead, base, newHead string) error {
	lost := map[string]bool{}
	for _, side := range []string{oldHead, base} {
		out, err := gitRunner(ctx, workDir, "diff", "--no-color", "--no-renames", "--name-only", "-z", side, newHead, "--")
		if err != nil {
			return fmt.Errorf("verify resolution: git diff --name-only: %w", err)
		}
		paths := strings.Split(out, "\x00")
		for _, p := range paths {
			if !isTasksFile(p) {
				continue
			}
			before, _, err := showFile(ctx, workDir, side, p)
			if err != nil {
				return err
			}
			resolved, exists, err := showFile(ctx, workDir, newHead, p)
			if err != nil {
				return err
			}
			completed := completedTasks(before)
			if !exists && len(completed) > 0 {
				resolved, err = archivedChecklist(ctx, workDir, side, newHead, p, paths)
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

// archivedChecklist looks for the documented move of an active change into
// one new archive directory relative to this parent. A pre-existing archive
// or an archive copy beside a surviving active change cannot satisfy a move.
func archivedChecklist(ctx context.Context, workDir, parent, newHead, source string, changedPaths []string) (string, error) {
	relative, active := strings.CutPrefix(source, changesDir)
	name, file, _ := strings.Cut(relative, "/")
	if !active || name == "archive" || file != "tasks.md" {
		return "", nil
	}
	entry, err := treeEntryMode(ctx, workDir, newHead, changesDir+name)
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
		entry, err := treeEntryMode(ctx, workDir, parent, archiveDir+dir)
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
	content, _, err := showFile(ctx, workDir, newHead, destination)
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

// treeEntryMode returns an empty result only after Git successfully searches
// the tree for the literal path. NUL termination preserves the exact output.
func treeEntryMode(ctx context.Context, workDir, rev, p string) (string, error) {
	out, err := gitRunner(ctx, workDir, "--literal-pathspecs", "ls-tree", "-z", "--format=%(objectmode)", rev, "--", p)
	if cerr := ctx.Err(); cerr != nil {
		return "", fmt.Errorf("verify resolution: %w", cerr)
	}
	if err != nil {
		return "", fmt.Errorf("verify resolution: git ls-tree %s:%s: %w", rev, p, err)
	}
	return out, nil
}

// showFile reads a regular file. Only a successful tree lookup can establish
// that it is absent.
func showFile(ctx context.Context, workDir, rev, p string) (string, bool, error) {
	mode, err := treeEntryMode(ctx, workDir, rev, p)
	if err != nil || mode == "" {
		return "", false, err
	}
	if mode != "100644\x00" && mode != "100755\x00" {
		return "", false, fmt.Errorf("%w: expected a regular checklist file at %s:%s", ErrUnsafeResolution, rev, p)
	}
	out, err := gitRunner(ctx, workDir, "show", rev+":"+p)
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
	// URLVerified reports whether GitHub returned a URL for the requested PR.
	URLVerified bool
	// Number is the PR number.
	Number int
	// State is OPEN, CLOSED or MERGED.
	State string
	// Merged reports a non-empty mergedAt.
	Merged bool
	// IsDraft reports whether the PR is a Draft.
	IsDraft bool
	// DraftKnown reports whether GitHub supplied a Draft status.
	DraftKnown bool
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
	// LabelsComplete reports whether the response includes labels below the
	// gh export limit, so an omitted label can be treated as absent.
	LabelsComplete bool
	// MilestoneNumber is the attached milestone number, or zero when absent.
	MilestoneNumber int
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
	"headRepository,headRepositoryOwner,mergeable,mergeStateStatus,labels,milestone"

// gh pr view exports at most 100 labels without an indication of truncation.
const prSnapshotLabelLimit = 100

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
		IsDraft           *bool  `json:"isDraft"`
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
		Milestone *struct {
			Number int `json:"number"`
		} `json:"milestone"`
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
	returnedRepo, returnedNumber, urlErr := ParsePRURL(v.URL)
	s := PRSnapshot{
		URL:              prURL,
		URLVerified:      urlErr == nil && returnedNumber == number && strings.EqualFold(returnedRepo, repo),
		Number:           v.Number,
		State:            strings.ToUpper(strings.TrimSpace(v.State)),
		Merged:           strings.TrimSpace(v.MergedAt) != "",
		IsDraft:          v.IsDraft != nil && *v.IsDraft,
		DraftKnown:       v.IsDraft != nil,
		BaseRefName:      v.BaseRefName,
		HeadRefName:      v.HeadRefName,
		HeadSHA:          strings.ToLower(strings.TrimSpace(v.HeadRefOid)),
		Mergeable:        strings.ToUpper(strings.TrimSpace(v.Mergeable)),
		MergeStateStatus: strings.ToUpper(strings.TrimSpace(v.MergeStateStatus)),
		LabelsComplete:   v.Labels != nil && len(v.Labels) < prSnapshotLabelLimit,
	}
	s.SameRepo = v.IsCrossRepository != nil && !*v.IsCrossRepository &&
		v.HeadRepository != nil && v.HeadRepositoryOwner != nil &&
		strings.EqualFold(v.HeadRepositoryOwner.Login+"/"+v.HeadRepository.Name, repo)
	for _, l := range v.Labels {
		s.Labels = append(s.Labels, l.Name)
	}
	if v.Milestone != nil {
		s.MilestoneNumber = v.Milestone.Number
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
