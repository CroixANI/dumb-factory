package main

import (
	_ "embed"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

//go:embed testdata/ready-slots-config.json
var readySlotsConfigJSON string

const (
	slotsE2EConflict = "conflict"
	slotsE2EFailedCI = "failed CI after slot reuse"
)

type slotsE2EOutcome struct {
	trace []string
	tree  string
	slots map[int][]string
}

func TestReadySlotReuseCLIEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("full CLI slot reuse runs nightly and before release")
	}
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux isolated XDG state")
	}
	for variant, limit := range map[string]int{slotsE2EConflict: 3, slotsE2EFailedCI: 2} {
		t.Run(variant, func(t *testing.T) {
			var limited, unlimited slotsE2EOutcome
			t.Run("limit", func(t *testing.T) { limited = runSlotsE2E(t, variant, limit) })
			t.Run("default", func(t *testing.T) { unlimited = runSlotsE2E(t, variant, 0) })
			if t.Failed() {
				return
			}
			if limited.tree != unlimited.tree {
				t.Fatalf("final main differs: limit %s, default %s", limited.tree, unlimited.tree)
			}
			early := slices.Index(limited.trace, "dispatch #2 open=[101]")
			if early < 0 || early > slices.Index(limited.trace, "merge #101 open=[102]") ||
				slices.Index(unlimited.trace, "dispatch #2 open=[]") < slices.Index(unlimited.trace, "merge #101 open=[]") {
				t.Fatalf("second dispatch: limit %q, default %q", limited.trace, unlimited.trace)
			}
			for issue, events := range unlimited.slots {
				if len(events) != 0 || len(limited.slots[issue]) == 0 {
					t.Fatalf("slot transitions for #%d: limit %v, default %v", issue, limited.slots[issue], events)
				}
			}
		})
	}
}

func slotsE2EExpectedTrace(variant string, limited bool) []string {
	switch {
	case variant == slotsE2EConflict && limited:
		return []string{
			"dispatch #1 open=[]", "create #101 for #1 open=[101]", "dispatch #2 open=[101]", "create #102 for #2 open=[101 102]",
			"merge #101 open=[102]", "dispatch #3 open=[102]", "create #103 for #3 open=[102 103]",
			"main changed open=[102 103]", "repair #2 open=[102 103]", "merge #102 open=[103]", "merge #103 open=[]",
		}
	case variant == slotsE2EConflict:
		return []string{
			"dispatch #1 open=[]", "create #101 for #1 open=[101]", "merge #101 open=[]",
			"dispatch #2 open=[]", "create #102 for #2 open=[102]", "main changed open=[102]", "repair #2 open=[102]", "merge #102 open=[]",
			"dispatch #3 open=[]", "create #103 for #3 open=[103]", "merge #103 open=[]",
		}
	case limited:
		return []string{
			"dispatch #1 open=[]", "create #101 for #1 open=[101]", "dispatch #2 open=[101]", "create #102 for #2 open=[101 102]",
			"ci failed #101 open=[101 102]", "rerun #101 open=[101 102]", "merge #101 open=[102]",
			"dispatch #3 open=[102]", "create #103 for #3 open=[102 103]", "merge #102 open=[103]", "merge #103 open=[]",
		}
	default:
		return []string{
			"dispatch #1 open=[]", "create #101 for #1 open=[101]", "ci failed #101 open=[101]", "rerun #101 open=[101]", "merge #101 open=[]",
			"dispatch #2 open=[]", "create #102 for #2 open=[102]", "merge #102 open=[]",
			"dispatch #3 open=[]", "create #103 for #3 open=[103]", "merge #103 open=[]",
		}
	}
}

func runSlotsE2E(t *testing.T, variant string, limit int) slotsE2EOutcome {
	t.Helper()
	f := newSlotsE2E(t, limit)
	owner := f.start("owner")
	f.settleSlots([]int{1, 2}, []int{1})
	if limit > 0 {
		reason := `msg="skipping blocked issue" issue=3 `
		if limit == 2 {
			reason = `msg="open issue PR limit reached" limit=2 prs=2 reservations=0`
		}
		waitForSlotsE2E(t, reason, func() bool { return strings.Contains(readResumeE2E(t, owner.log), reason) })
	}
	f.observeAgain(101)
	if variant == slotsE2EFailedCI {
		f.failCI(1)
		f.waitTrace("rerun #101")
		f.settleSlots([]int{1, 2}, []int{1})
	}
	f.merge(1)
	f.settleSlots([]int{2, 3}, []int{2})
	if variant == slotsE2EConflict {
		head := f.prHead(2)
		f.changeMain("notes.txt", "main\n")
		f.waitTrace("repair #2")
		waitForSlotsE2E(t, "pushed conflict repair", func() bool { return f.prHead(2) != head })
		f.settleSlots([]int{2, 3}, []int{2})
	}
	f.merge(2)
	f.settleSlots([]int{3}, []int{3})
	f.merge(3)
	f.settleSlots(nil, nil)
	owner.stop(t)
	f.assertStopped()

	outcome := slotsE2EOutcome{trace: f.operations(slotsE2ETraceFile), tree: gittest.Git(t, f.remote, false, "rev-parse", "main^{tree}")}
	if want := slotsE2EExpectedTrace(variant, limit > 0); !slices.Equal(outcome.trace, want) {
		t.Fatalf("trace:\n%s\nwant:\n%s", strings.Join(outcome.trace, "\n"), strings.Join(want, "\n"))
	}
	f.assertSlotsGitHub(variant, limit)
	outcome.slots = f.assertSlotsTelemetry(variant, limit)
	f.assertSlotsLog(owner)
	return outcome
}

func newSlotsE2E(t *testing.T, limit int) *resumeE2E {
	t.Helper()
	f := newDeliveryE2E(t, readySlotsConfigJSON, func(f *resumeE2E, _ time.Time) {
		gittest.WriteFile(t, f.checkout, "notes.txt", "base\n")
		f.main = gittest.CommitAll(t, f.checkout, "Add notes")
		gittest.Git(t, f.checkout, false, "push", "origin", "main")
		writeResumeE2EJSON(t, filepath.Join(f.dir, slotsE2EStateFile), slotsE2EGitHub{Limit: limit, Issues: []slotsE2EIssue{
			{Number: 1, Title: "Add alpha", Body: "Create alpha.txt.", File: "alpha.txt", Content: "alpha\n"},
			{Number: 2, Title: "Replace notes", Body: "Replace the notes.", File: "notes.txt", Content: "beta\n", Resolution: "beta\nmain\n"},
			{Number: 3, Title: "Add gamma", Body: "Blocked by #1\n\nCreate gamma.txt.", File: "gamma.txt", Content: "gamma\n", Blocker: 1},
		}})
	})
	bin := filepath.Join(f.dir, "bin")
	testcmd.Install(t, filepath.Join(bin, "gh"), "resume-peer", "slots-gh")
	testcmd.Install(t, filepath.Join(bin, "fake-developer"), "resume-peer", "slots-developer")
	if limit > 0 {
		setOpenIssuePRLimit(t, f.dir, limit)
	}
	f.processTimeout = 4 * time.Minute
	return f
}

func waitForSlotsE2E(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(75 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (f *resumeE2E) slotsGitHub() slotsE2EGitHub {
	f.t.Helper()
	var gh slotsE2EGitHub
	updateSlotsE2E(f.t, f.dir, func(current *slotsE2EGitHub) bool {
		gh = *current
		return false
	})
	return gh
}

func (f *resumeE2E) issuePR(gh slotsE2EGitHub, issue int) slotsE2EPR {
	f.t.Helper()
	for _, pr := range gh.PRs {
		if pr.Issue == issue {
			return pr
		}
	}
	f.t.Fatalf("no PR for issue #%d", issue)
	return slotsE2EPR{}
}

func (f *resumeE2E) prHead(issue int) string {
	f.t.Helper()
	return gittest.Git(f.t, f.remote, false, "rev-parse", "refs/heads/"+f.issuePR(f.slotsGitHub(), issue).Branch)
}

func (f *resumeE2E) settleSlots(limited, unlimited []int) {
	f.t.Helper()
	want := limited
	var gh slotsE2EGitHub
	readResumeE2EJSON(f.t, filepath.Join(f.dir, slotsE2EStateFile), &gh)
	if gh.Limit == 0 {
		want = unlimited
	}
	waitForSlotsE2E(f.t, fmt.Sprintf("Ready PRs waiting for issues %v", want), func() bool {
		if testcmd.Exists(filepath.Join(f.dir, "harness-active")) {
			return false
		}
		s, err := f.store.ReadState()
		if err != nil || s.Status != store.ProcessRunning {
			return false
		}
		var waiting []int
		for _, w := range s.Waiting {
			waiting = append(waiting, w.IssueNumber)
		}
		for _, slot := range s.SlotActivity {
			if slot.Busy && slot.Stage != store.StageWaitingMerge {
				return false
			}
			if slot.Busy {
				waiting = append(waiting, slot.IssueNumber)
			}
		}
		slices.Sort(waiting)
		var open []int
		for _, pr := range f.slotsGitHub().PRs {
			if !pr.Merged {
				open = append(open, pr.Issue)
			}
		}
		return slices.Equal(waiting, want) && slices.Equal(open, want)
	})
}

func (f *resumeE2E) observeAgain(pr int) {
	f.t.Helper()
	kind := fmt.Sprintf("snapshot-%d", pr)
	count := func() int {
		n := 0
		for _, op := range f.operations("gh-operations") {
			if op == kind {
				n++
			}
		}
		return n
	}
	before := count()
	waitForSlotsE2E(f.t, "another observation of PR #"+fmt.Sprint(pr), func() bool { return count() > before })
}

func (f *resumeE2E) waitTrace(entry string) {
	f.t.Helper()
	waitForSlotsE2E(f.t, entry, func() bool {
		return slices.ContainsFunc(f.operations(slotsE2ETraceFile), func(line string) bool { return strings.HasPrefix(line, entry+" ") })
	})
}

func (f *resumeE2E) failCI(issue int) {
	f.t.Helper()
	head := f.prHead(issue)
	updateSlotsE2E(f.t, f.dir, func(gh *slotsE2EGitHub) bool {
		pr := f.issuePR(*gh, issue)
		gh.Runs = append(gh.Runs, slotsE2ERun{ID: int64(9000 + pr.Number), PR: pr.Number, Attempt: 1, Head: head, Failed: true})
		gh.trace(f.t, f.dir, "ci failed #%d", pr.Number)
		return true
	})
}

func (f *resumeE2E) merge(issue int) {
	f.t.Helper()
	git := func(args ...string) string { return gittest.Git(f.t, f.remote, false, args...) }
	updateSlotsE2E(f.t, f.dir, func(gh *slotsE2EGitHub) bool {
		pr := gh.pr(f.issuePR(*gh, issue).Number)
		main, head := git("rev-parse", "refs/heads/main"), git("rev-parse", "refs/heads/"+pr.Branch)
		tree := git("merge-tree", "--write-tree", main, head)
		if strings.Contains(tree, "\n") {
			f.t.Fatalf("PR #%d does not merge cleanly: %s", pr.Number, tree)
		}
		commit := git("commit-tree", tree, "-p", main, "-p", head, "-m", fmt.Sprintf("Merge pull request #%d", pr.Number))
		git("update-ref", "refs/heads/main", commit, main)
		pr.Merged = true
		gh.issue(issue).Closed = true
		gh.trace(f.t, f.dir, "merge #%d", pr.Number)
		return true
	})
}

func (f *resumeE2E) changeMain(path, content string) {
	f.t.Helper()
	scratch := filepath.Join(f.t.TempDir(), "scratch")
	gittest.Git(f.t, filepath.Dir(scratch), false, "clone", "-q", f.remote, scratch)
	gittest.WriteFile(f.t, scratch, path, content)
	head := gittest.CommitAll(f.t, scratch, "Change "+path+" on main")
	updateSlotsE2E(f.t, f.dir, func(gh *slotsE2EGitHub) bool {
		gittest.Git(f.t, f.remote, false, "fetch", "-q", scratch, "refs/heads/main:refs/heads/main")
		if got := gittest.Git(f.t, f.remote, false, "rev-parse", "refs/heads/main"); got != head {
			f.t.Fatalf("main at %s, want %s", got, head)
		}
		gh.trace(f.t, f.dir, "main changed")
		return false
	})
}

func (f *resumeE2E) assertSlotsGitHub(variant string, limit int) {
	f.t.Helper()
	gh := f.slotsGitHub()
	wantPeak := 1
	if limit > 0 {
		wantPeak = 2
	}
	if gh.PeakPRs != wantPeak || len(gh.PRs) != 3 {
		f.t.Fatalf("peak open PRs %d, want %d; PRs %+v", gh.PeakPRs, wantPeak, gh.PRs)
	}
	for _, issue := range gh.Issues {
		pr := f.issuePR(gh, issue.Number)
		if !issue.Closed || !pr.Merged || !slices.Equal(pr.Labels, []string{slotsE2ELabel}) {
			f.t.Fatalf("issue %+v, PR %+v", issue, pr)
		}
	}
	files := map[string]string{"alpha.txt": "alpha", "gamma.txt": "gamma", "notes.txt": "beta"}
	pushes := 3
	if variant == slotsE2EConflict {
		files["notes.txt"], pushes = "beta\nmain", 4
	}
	for path, content := range files {
		if got := gittest.Git(f.t, f.remote, false, "show", "main:"+path); got != content {
			f.t.Fatalf("main:%s = %q, want %q", path, got, content)
		}
	}
	if attempts := f.operations("push-attempts"); len(attempts) != pushes || len(f.operations("pushed-refs")) != pushes {
		f.t.Fatalf("pushes %v, ref updates %v", attempts, f.operations("pushed-refs"))
	}
	ops := f.operations("gh-operations")
	counts := map[string]int{}
	for _, op := range ops {
		counts[op]++
	}
	wantReruns := 0
	if variant == slotsE2EFailedCI {
		wantReruns = 1
	}
	if counts["create"] != 3 || counts["add-label"] != 3 || counts["rerun"] != wantReruns || counts["unexpected"] != 0 {
		f.t.Fatalf("GitHub operations %v", counts)
	}
	worktrees := gittest.Git(f.t, f.checkout, false, "worktree", "list", "--porcelain")
	if strings.Count(worktrees, "worktree ") != 1 {
		f.t.Fatalf("unexpected worktree registrations: %s", worktrees)
	}
}

func (f *resumeE2E) assertSlotsTelemetry(variant string, limit int) map[int][]string {
	f.t.Helper()
	ids, err := f.store.RunIDs()
	if err != nil || len(ids) != 3 {
		f.t.Fatalf("runs %v, %v", ids, err)
	}
	transitions := map[int][]string{}
	for _, id := range ids {
		sum, err := f.store.ReadSummary(id)
		if err != nil {
			f.t.Fatal(err)
		}
		if _, seen := transitions[sum.IssueNumber]; seen || sum.Kind != store.KindIssue || sum.Stage != store.StageCompleted ||
			sum.Status != store.StatusSucceeded || sum.FinishedAt == nil || sum.PRURL != slotsE2EURL(slotsE2EPRBase+sum.IssueNumber) {
			f.t.Fatalf("run summary %+v", sum)
		}
		log, err := f.store.ReadEvents(id)
		if err != nil {
			f.t.Fatal(err)
		}
		events := []string{}
		for _, event := range log.Events {
			if event.Type == store.EventSlotReleased || event.Type == store.EventRepairAssigned {
				events = append(events, event.Type)
			}
		}
		transitions[sum.IssueNumber] = events
	}
	if limit == 0 {
		return transitions
	}
	repaired := 1
	if variant == slotsE2EConflict {
		repaired = 2
	}
	for issue, events := range transitions {
		want := []string{store.EventSlotReleased}
		if issue == repaired {
			want = append(want, store.EventRepairAssigned, store.EventSlotReleased)
		}
		if !slices.Equal(events, want) {
			f.t.Fatalf("slot transitions for #%d: %v, want %v", issue, events, want)
		}
	}
	return transitions
}

func (f *resumeE2E) assertSlotsLog(owner *resumeE2EProcess) {
	f.t.Helper()
	output := readResumeE2E(f.t, owner.log)
	for issue := 1; issue <= 3; issue++ {
		requireOneClaimResult(f.t, output, issue, "merged")
	}
}

func requireOneClaimResult(t *testing.T, output string, issue int, result string) {
	t.Helper()
	results := 0
	for _, line := range strings.Split(output, "\n") {
		if (strings.Contains(line, `msg="slot released"`) || strings.Contains(line, `msg="pending claim retired"`)) &&
			strings.Contains(line, fmt.Sprintf(" issue=%d ", issue)) {
			results++
			requireResumeE2EText(t, line, "result="+result)
		}
	}
	if results != 1 {
		t.Fatalf("issue #%d finished %d times:\n%s", issue, results, output)
	}
}

func (f *resumeE2E) addDependentIssue() {
	f.t.Helper()
	editCLIConfig(f.t, f.dir, func(cfg *config.Config) { cfg.HoldFailedIssues, cfg.PollInterval = true, 10 })
	f.processTimeout = 2 * time.Minute
	path := filepath.Join(f.dir, "github.json")
	var gh resumeE2EGitHub
	readResumeE2EJSON(f.t, path, &gh)
	gh.Dependent = true
	writeResumeE2EJSON(f.t, path, gh)
}

func (f *resumeE2E) mergeBeforeDependent(owner *resumeE2EProcess, busy int) {
	f.t.Helper()
	dependent := fmt.Sprintf("developer #%d", resumeE2EDependent)
	s, err := f.store.ReadState()
	if err != nil || s.BusySlots != busy || slices.Contains(f.operations("harness-calls"), dependent) {
		f.t.Fatalf("before closure: state %+v, harness %v, %v", s, f.operations("harness-calls"), err)
	}
	requireResumeE2EText(f.t, readResumeE2E(f.t, owner.log), fmt.Sprintf(`msg="skipping blocked issue" issue=%d`, resumeE2EDependent))
	path := filepath.Join(f.dir, "github.json")
	var gh resumeE2EGitHub
	readResumeE2EJSON(f.t, path, &gh)
	gh.Merged = true
	writeResumeE2EJSON(f.t, path, gh)
	held := fmt.Sprintf(`msg="issue held after failure until restart" slot=1 issue=%d`, resumeE2EDependent)
	waitForSlotsE2E(f.t, "dependent dispatch after closure", func() bool {
		return strings.Contains(readResumeE2E(f.t, owner.log), held)
	})
	if calls := f.operations("harness-calls"); !slices.Equal(calls, []string{"developer", "reviewer", dependent}) {
		f.t.Fatalf("harness invocations = %v", calls)
	}
	output := readResumeE2E(f.t, owner.log)
	requireOneClaimResult(f.t, output, 97, "merged")
	requireOneClaimResult(f.t, output, resumeE2EDependent, "failed")
	waitForSlotsE2E(f.t, "terminal resume and dependent runs", func() bool {
		ids, err := f.store.RunIDs()
		if err != nil || len(ids) != 2 {
			return false
		}
		var kinds []string
		for _, id := range ids {
			sum, err := f.store.ReadSummary(id)
			if err != nil || sum.FinishedAt == nil || sum.Slot != 1 {
				return false
			}
			switch {
			case sum.Kind == store.KindResume && sum.IssueNumber == 97 && sum.Stage == store.StageCompleted && sum.Status == store.StatusSucceeded:
			case sum.Kind == store.KindIssue && sum.IssueNumber == resumeE2EDependent && sum.Status == store.StatusFailed:
			default:
				return false
			}
			kinds = append(kinds, sum.Kind)
		}
		slices.Sort(kinds)
		return slices.Equal(kinds, []string{store.KindIssue, store.KindResume})
	})
}
