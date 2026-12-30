package delivery

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func TestChangeSizePathGroups(t *testing.T) {
	cases := map[string]string{
		"src/program.go": "code", "src/lib.rs": "code", "app/view.tsx": "code", "lib/parse.py": "code",
		"pkg/foo_test.go": "tests", "py/test_utils.py": "tests", "web/app.test.tsx": "tests",
		"api/foo.spec.ts": "tests", "ruby/item_spec.rb": "tests", "java/ParserTest.java": "tests",
		"dotnet/ParserTests.cs": "tests", "ios/ParserSpec.swift": "tests", "src/test/scala/Helper.scala": "tests",
		"pkg/TESTDATA/input.json": "data", "web/__tests__/README.md": "data", "docs/tests/setup.json": "data",
		"polls/tests.py": "tests", "src/parser/tests.rs": "tests", "test.js": "tests", "test.cjs": "tests",
		"conftest.py": "tests", "spec/spec_helper.rb": "tests", "spec/factories/users.rb": "tests",
		"spec/support/login.rb": "tests", "spec/fixtures/a.json": "data", "e2e/login.ts": "tests",
		"cypress/e2e/a.cy.ts": "tests", "cypress/support/setup.ts": "tests", "App.Tests/AppFactory.cs": "tests",
		"App.Tests/App.Tests.csproj": "tests", "App.Test/data.json": "data", "src/integrationTest/java/Base.java": "tests",
		"src/androidTest/kotlin/Helper.kt": "tests", "test.json": "other", "contest.py": "code",
		"openspec/changes/demo/tasks.md": "documentation", "openspec/config.yaml": "documentation",
		"docs/examples/setup.py": "documentation", "docs/example.test.js": "tests",
		"openspec/specs/transport/spec.md": "documentation", "guide.MDX": "documentation", "LICENSE": "documentation",
		"Readme.TXT": "documentation", ".github/actions.yml": "other", "data.csv": "other", "feature.txt": "other",
		"OpenSpec/Config.yaml": "documentation", "openspec/examples/setup.go": "documentation",
		"internal/openspec/applydelta.go": "code", "internal/openspec/applydelta_test.go": "tests",
		"internal/openspec/testdata/delta-spec.md": "data", "internal/openspec/templates/new-spec.md.tmpl": "other",
		"internal/openspec/README.md": "documentation", "tools/OpenSpec/config.yaml": "other",
		"web/src/openspec/view.ts": "code", "docs/openspec/setup.py": "documentation",
	}
	cases["tests/fixtures/trace.ts"] = "data"
	cases["spike/fixtures/multi/Lib/Calc.cs"] = "data"
	cases["src/__snapshots__/App.test.tsx.snap"] = "data"
	cases["docs/fixtures/readme.md"] = "data"
	cases["myfixtures/trace.ts"] = "code"
	cases["src/__snapshots__old/App.snap"] = "other"
	cases["tests/App.csproj.bak"] = "data"
	for _, ext := range []string{".csproj", ".fsproj", ".vbproj"} {
		cases["src/Lib.Tests"+ext] = "other"
		cases["tests/Lib"+ext] = "tests"
	}
	for _, dir := range []string{"testdata", "FiXtUrEs", "__FIXTURES__", "__SNAPSHOTS__"} {
		cases[dir+"/multi/Lib.Tests/Lib.Tests.csproj"] = "data"
		for _, name := range []string{"foo_test.go", "README.md", "snapshot", "Lib.fsproj", "Lib.vbproj"} {
			cases["tests/"+dir+"/nested/"+name] = "data"
		}
	}
	for _, dir := range []string{"test", "tests", "__tests__", "__mocks__", "spec", "e2e", "cypress", "integrationTest", "androidTest", "App.Test", "App.Tests"} {
		cases[dir+"/nested/source.GO"] = "tests"
		cases[dir+"/nested/Lib.CSPROJ"] = "tests"
		cases[dir+"/nested/output.golden"] = "data"
		cases[dir+"/README.md"] = "data"
	}
	cases["testdata2/helper.go"] = "code"
	cases["__fixtures__.md"] = "documentation"
	cases["tests/output"] = "data"
	for name, group := range cases {
		counts := store.ChangeSize{TestData: &store.LineCounts{}}
		got := changeSizeGroup(&counts, name)
		want := map[string]*store.LineCounts{"data": counts.TestData, "code": &counts.Code, "tests": &counts.Tests,
			"documentation": &counts.Documentation, "other": &counts.Other}
		if got != want[group] {
			t.Errorf("%q did not count under %s", name, group)
		}
	}
}

func TestChangeSizeNumstatPathsAndInvalidOutput(t *testing.T) {
	var got store.ChangeSize
	raw := "2\t1\tsrc/a \"é\"\n.go\x00" +
		"3\t4\t\x00old\tpath.go\x00tests/new \"名\"\nname.go\x00" +
		"-\t-\tassets/file.png\x00" +
		"-\t-\t\x00old.png\x00tests/new.png\x00"
	if err := accumulateNumstat(raw, &got); err != nil {
		t.Fatal(err)
	}
	if want := (store.ChangeSize{Code: store.LineCounts{Added: 2, Deleted: 1}, Tests: store.LineCounts{Added: 3, Deleted: 4}}); got != want {
		t.Fatalf("size = %+v, want %+v", got, want)
	}
	for _, invalid := range []string{
		"0\t1\tfile.go", "0\t1\t\x00old.go\x00", "0\t1\t\x00\x00new.go\x00",
		"-\t1\tfile.go\x00", "x\t1\tfile.go\x00", "18446744073709551615\t0\ta.go\x001\t0\tb.go\x00",
	} {
		if err := accumulateNumstat(invalid, &store.ChangeSize{}); err == nil {
			t.Errorf("accepted invalid numstat %q", invalid)
		}
	}
}

func TestChangeSizeFromCommitsAfterSlotReuse(t *testing.T) {
	const branch = "feat/issue-7-size"
	ctx := context.Background()
	repo, _, main := newTaskRoot(t, branch)
	gitFixture(t, repo, "checkout", "-q", "main")
	oldText := strings.Repeat("Unchanged line for rename similarity.\n", 12) + "before\n"
	writeFixture(t, repo, "rename.go", oldText)
	writeFixture(t, repo, "move.py", oldText)
	writeFixture(t, repo, "asset.bin", "\x00original\n")
	gitFixture(t, repo, "add", "-A")
	gitFixture(t, repo, "commit", "-qm", "rename candidates")
	base := gitFixture(t, repo, "rev-parse", "HEAD")

	worktree := t.TempDir()
	gitFixture(t, repo, "worktree", "add", "-qb", "feat/rename", worktree, base)
	newName := "testdata/renamed.go"
	if runtime.GOOS != "windows" {
		newName = "testdata/an \"é\"\nname\t.go"
	}
	writeFixture(t, worktree, newName, strings.TrimSuffix(oldText, "before\n")+"after\n")
	gitFixture(t, worktree, "rm", "-q", "rename.go")
	writeFixture(t, worktree, "docs/moved.py", oldText)
	gitFixture(t, worktree, "rm", "-q", "move.py")
	writeFixture(t, worktree, "asset.bin", "\x00new\nbinary\n")
	writeFixture(t, worktree, "new.go", "package feature\n")
	gitFixture(t, worktree, "add", "-A")
	gitFixture(t, worktree, "commit", "-qm", "rename and update")
	head := gitFixture(t, worktree, "rev-parse", "HEAD")

	commitFix(t, repo, "main-only.txt")
	gitFixture(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD", main)
	writeFixture(t, repo, ".gitattributes", "*.go -diff\n")
	gitFixture(t, repo, "worktree", "remove", worktree)
	gitFixture(t, repo, "worktree", "add", "-q", "--detach", worktree, "main")
	t.Cleanup(func() { gitFixture(t, repo, "worktree", "remove", worktree) })

	env := startTeleEnv(t, 1, nil)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
	tr.published(testPRURL, branch)
	tr.releaseSlot()
	other := env.tele.beginIssue(1, &github.Issue{Number: 8})
	tr.recordChangeSize(ctx, repo, head)
	other.finishIssue(ResultFailed)
	tr.finishIssue(ResultMerged)
	want := store.ChangeSize{BaseSHA: base, HeadSHA: head, Code: store.LineCounts{Added: 1}, TestData: &store.LineCounts{Added: 1, Deleted: 1}}
	runs := env.runs()
	run := runForIssue(t, runs, 7)
	if !run.SlotReleased() || !reflect.DeepEqual(run.ChangeSizes, []store.ChangeSize{want}) {
		t.Fatalf("released run size = %+v, want %+v", run.ChangeSizes, want)
	}
	if other := runForIssue(t, runs, 8); other.CurrentSlot() != 1 || len(other.ChangeSizes) != 0 {
		t.Fatalf("reused slot run size = %+v", other.ChangeSizes)
	}
	log, err := env.store().ReadEvents(run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range log.Events {
		if event.Type == store.EventChangeSize && event.ChangeSize != nil && reflect.DeepEqual(*event.ChangeSize, want) {
			return
		}
	}
	t.Fatal("change size event missing")
}

func TestChangeSizeWithoutGitAttrSourceOption(t *testing.T) {
	dir, head, _ := newTaskRoot(t, "feat/size")
	base := gitFixture(t, dir, "rev-parse", head+"^")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	testcmd.Install(t, filepath.Join(bin, "git"), "git-without-attr-source", realGit)
	t.Setenv("PATH", bin)
	got, err := measureChangeSize(context.Background(), dir, head)
	want := store.ChangeSize{TestData: &store.LineCounts{}, BaseSHA: base, HeadSHA: head,
		Documentation: store.LineCounts{Added: 1, Deleted: 1}, Other: store.LineCounts{Added: 1}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("size = %+v, %v, want %+v", got, err, want)
	}
}

func TestPublishRecordsChangeSize(t *testing.T) {
	e := newMatrixEnv(t, matrixCell{}, "resolve", false)
	head := e.headLocal()
	base := gitFixture(t, e.repo, "rev-parse", head+"^")
	env := startTeleEnv(t, 1, nil)
	tr := env.tele.beginIssue(1, e.issue())
	r := newHostRepairer(e.wm, e.cfg.Repo, e.dir, e.cell.branch(), "test", taskPrompts{}, discardLogger(), nil)
	pub := publish(withTrace(context.Background(), tr), publishRequest{
		repo: e.cfg.Repo, workDir: e.dir, registry: e.registry,
		checkout: git.VerifiedCheckout{Branch: e.cell.branch(), HeadSHA: head},
		create:   publishOptions{IssueNumber: matrixIssue, IssueTitle: e.issue().Title, Milestone: "m1"},
	}, r)
	if pub.err != nil || pub.gateStopped() || pub.url != testPRURL || e.headRemote() != head {
		t.Fatalf("publication = %+v, want head %s", pub, head)
	}
	tr.published(pub.url, e.cell.branch())
	tr.finishIssue(ResultMerged)
	want := store.ChangeSize{TestData: &store.LineCounts{}, BaseSHA: base, HeadSHA: head, Other: store.LineCounts{Added: 1}}
	if sizes := runForIssue(t, env.runs(), matrixIssue).ChangeSizes; !reflect.DeepEqual(sizes, []store.ChangeSize{want}) {
		t.Errorf("published sizes = %+v, want %+v", sizes, want)
	}
}

func TestArchiveOmitsChangeSize(t *testing.T) {
	dir, head, _ := newTaskRoot(t, github.ArchiveBranchName(5))
	env := startTeleEnv(t, 1, nil)
	tr := env.tele.beginArchive(github.MilestoneInfo{Number: 5, Title: "release/1"}, []string{"demo"})
	tr.recordChangeSize(context.Background(), dir, head)
	tr.finishArchive(PRMerged, nil)
	if sizes := runForIssue(t, env.runs(), 0).ChangeSizes; len(sizes) != 0 {
		t.Errorf("archive sizes = %+v", sizes)
	}
}

func TestPublicationRecordsChangeSizeAndIgnoresGitFailure(t *testing.T) {
	const branch = "feat/issue-7-x"
	for _, scenario := range []string{"issue", "archive", "failed count"} {
		scenario := scenario
		t.Run(scenario, func(t *testing.T) {
			dir, head, _ := newTaskRoot(t, branch)
			base := gitFixture(t, dir, "rev-parse", head+"^")
			env := startTeleEnv(t, 1, nil)
			tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
			state := cleanState("1")
			state.ref, state.sha = "refs/heads/"+branch, head
			gh := &fakeRunner{respond: func([]string) (string, error) { return testPRURL, nil }}
			gitRun := fakeGit(state)
			publisher := newTestPublisher(t, gh, gitRun)
			opts := publishOptions{Repo: "o/r", RepoDir: dir, WorkDir: dir, Branch: branch, IssueNumber: 7, Milestone: "m1"}
			switch scenario {
			case "archive":
				opts.IssueNumber = 0
			case "failed count":
				bin := t.TempDir()
				testcmd.Install(t, filepath.Join(bin, "git"), "fail")
				t.Setenv("PATH", bin)
			}
			url, err := publisher.publishPR(withTrace(context.Background(), tr), opts)
			if err != nil || url != testPRURL || len(gh.calls) != 1 || len(pushCalls(gitRun)) != 1 {
				t.Fatalf("publication = %q, %v, GitHub calls %v, pushes %v", url, err, gh.calls, pushCalls(gitRun))
			}
			tr.published(url, branch)
			tr.finishIssue(ResultMerged)
			var want []store.ChangeSize
			if scenario == "issue" {
				want = []store.ChangeSize{{TestData: &store.LineCounts{}, BaseSHA: base, HeadSHA: head, Documentation: store.LineCounts{Added: 1, Deleted: 1}, Other: store.LineCounts{Added: 1}}}
			}
			if got := runForIssue(t, env.runs(), 7).ChangeSizes; !reflect.DeepEqual(got, want) {
				t.Errorf("sizes = %+v, want %+v", got, want)
			}
			if logs := logText(env.logs); strings.Contains(logs, "change size unavailable") != (scenario == "failed count") {
				t.Errorf("logs = %s", logs)
			}
		})
	}
}

func TestChangeSizeGitBoundsAndMissingCommit(t *testing.T) {
	dir, head, _ := newTaskRoot(t, "feat/size")
	if got, err := measureChangeSize(context.Background(), dir, publishedSHA(0)); err == nil || got != (store.ChangeSize{}) {
		t.Fatalf("missing head size = %+v, %v", got, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	if got, err := measureChangeSize(ctx, dir, head); !errors.Is(err, context.DeadlineExceeded) || got != (store.ChangeSize{}) {
		t.Fatalf("timed out size = %+v, %v", got, err)
	}
	var output changeSizeOutput
	if _, err := output.Write(make([]byte, maxChangeSizeBytes)); err != nil {
		t.Fatal(err)
	}
	if _, err := output.Write([]byte("x")); err == nil || output.data.Len() != maxChangeSizeBytes {
		t.Fatalf("oversized output length = %d, err = %v", output.data.Len(), err)
	}
}

func TestReviewPushRecordsOnlyFactoryHead(t *testing.T) {
	const branch = "feat/issue-7-x"
	dir, initial, _ := newTaskRoot(t, branch)
	base := gitFixture(t, dir, "rev-parse", initial+"^")
	commitFix(t, dir, "main_test.go")
	pushed := gitFixture(t, dir, "rev-parse", "HEAD")
	commitFix(t, dir, "human.go")
	external := gitFixture(t, dir, "rev-parse", "HEAD")
	for _, head := range []string{pushed, external} {
		head := head
		t.Run(head, func(t *testing.T) {
			gh := &fakeGH{initialHead: initial, pushHead: pushed}
			rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
			coder := successCoder()
			loop := newTestLoop(t, 3, rev, coder, gh)
			skill := filepath.Join(".agents", "skills", "review-pr", "SKILL.md")
			writeFixture(t, dir, skill, "REVIEW SKILL")
			loop.repoRoot = dir
			loop.newCoder = func(int) runner.Coder {
				coder.onCall = func() { gh.fixHead = pushed }
				return coder
			}
			env := startTeleEnv(t, 1, nil)
			tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
			tr.published(testPRURL, branch)
			ctx := withTrace(context.Background(), tr)
			tr.recordChangeSize(ctx, dir, initial)
			if got := loop.run(ctx); got != reviewApproved || len(gh.pushes) != 1 || gh.remoteHead != pushed {
				t.Fatalf("review = %v, pushes = %v, head = %s", got, gh.pushes, gh.remoteHead)
			}
			snap := mergedSnapshot(testPRURL, time.Now())
			snap.HeadSHA = head
			obs := staticObserver(snap)
			if o := obs.read(ctx); o.kind != observedMerged {
				t.Fatalf("observation = %+v", o)
			}
			tr.finishIssue(ResultMerged)
			r := runForIssue(t, env.runs(), 7)
			want := []store.ChangeSize{
				{TestData: &store.LineCounts{}, BaseSHA: base, HeadSHA: initial, Documentation: store.LineCounts{Added: 1, Deleted: 1}, Other: store.LineCounts{Added: 1}},
				{TestData: &store.LineCounts{}, BaseSHA: base, HeadSHA: pushed, Documentation: store.LineCounts{Added: 1, Deleted: 1},
					Tests: store.LineCounts{Added: 1}, Other: store.LineCounts{Added: 1}},
			}
			if !reflect.DeepEqual(r.ChangeSizes, want) || r.Delivery == nil || r.Delivery.HeadSHA != head {
				t.Fatalf("sizes = %+v, delivery = %+v", r.ChangeSizes, r.Delivery)
			}
		})
	}
}

func TestCIFixPushRecordsChangeSize(t *testing.T) {
	const branch = "feat/issue-7-x"
	dir, initial, _ := newTaskRoot(t, branch)
	base := gitFixture(t, dir, "rev-parse", initial+"^")
	coder := successCoder()
	coder.onCall = func() { commitFix(t, dir, "main_test.go") }
	var pushes []string
	r := realRepairer(t, dir, branch, testPRURL, coder, &pushes)
	r.newCICoder = r.newCoder
	r.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		s := snap("MERGEABLE", "OPEN", r.expectedHead)
		s.HeadRefName = branch
		return s, nil
	}
	env := startTeleEnv(t, 1, nil)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
	tr.published(testPRURL, branch)
	s := snap("MERGEABLE", "OPEN", initial)
	action, err := r.runCI(withTrace(context.Background(), tr), s, &github.CIFailure{RunID: 1, Attempt: 1}, filepath.Join(t.TempDir(), "ci.json"), false, nil, nil, nil)
	head := gitFixture(t, dir, "rev-parse", "HEAD")
	if err != nil || action.stop || action.head != head || head == initial || len(pushes) != 1 {
		t.Fatalf("CI repair = %+v, %v, head = %s, pushes = %v", action, err, head, pushes)
	}
	tr.finishIssue(ResultMerged)
	want := store.ChangeSize{TestData: &store.LineCounts{}, BaseSHA: base, HeadSHA: head, Tests: store.LineCounts{Added: 1},
		Documentation: store.LineCounts{Added: 1, Deleted: 1}, Other: store.LineCounts{Added: 1}}
	if got := runForIssue(t, env.runs(), 7).ChangeSizes; !reflect.DeepEqual(got, []store.ChangeSize{want}) {
		t.Errorf("CI sizes = %+v, want %+v", got, want)
	}
}

func TestResumeRecordsPendingPushSize(t *testing.T) {
	for _, tc := range []struct {
		name             string
		stop             repairedFixStop
		afterFix         int
		afterApproval    bool
		wantOtherAdded   uint64
		foreign, missing bool
	}{
		{name: "review fix", stop: stopAfterPendingPush, wantOtherAdded: 2},
		{name: "last conflict resolution after approval", afterApproval: true, wantOtherAdded: 3},
		{name: "conflict resolution after fix", stop: stopAfterPendingPush, afterFix: 1, wantOtherAdded: 3},
		{name: "confirmed fix", stop: stopAfterPush},
		{name: "foreign head", stop: stopAfterPendingPush, foreign: true},
		{name: "missing local commit", stop: stopAfterPendingPush, missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var k *ckEnv
			if tc.afterApproval {
				k = ordinaryRepair(t, true, false, true, 2).ckEnv
			} else {
				k = ordinaryRepairedFix(t, 0, tc.afterFix, tc.stop)
			}
			base := gitFixture(t, k.f.clone, "rev-parse", "origin/main")
			if !tc.missing {
				gitFixture(t, k.f.clone, "fetch", "-q", "origin", rsBranch)
			}
			head := k.f.head
			if tc.foreign {
				head = base
				k.e.gh.set(func(g *authGH) { g.head = head })
			}
			a, err := NewResumeEvidenceAuthorizer(k.e.cfg, k.e.gh.client(), k.e.recs, ResumeTarget{Repo: "o/r", PR: handoffPR, Head: head})
			if err != nil {
				t.Fatal(err)
			}
			k.f.step.WaitProvider = nil
			k.f.reviewer.errs = []error{quotaErr(time.Time{})}
			k.f.reviewer.results = []*runner.ReviewResult{nil}
			env := startTeleEnv(t, 1, nil)
			tr := env.tele.begin(store.BlueprintIssue, store.RunSummary{Kind: store.KindResume, Slot: 1, IssueNumber: 97, PRURL: rsPR, Branch: rsBranch})
			result, err := runResume(withTrace(context.Background(), tr), a, k.f.step)
			if tc.foreign {
				wantAuthRefusal(t, err, ResumeRefusedForeign)
			} else if result.Action != ResumeActionReview || result.LastStep.Reason != ResumeStepQuota || k.f.reviewer.calls != 1 {
				t.Fatalf("resume = %+v, %v, reviewer calls = %d", result, err, k.f.reviewer.calls)
			}
			tr.finishIssue(ResultCanceled)
			var want []store.ChangeSize
			if tc.wantOtherAdded != 0 {
				want = []store.ChangeSize{{TestData: &store.LineCounts{}, BaseSHA: base, HeadSHA: head, Documentation: store.LineCounts{Added: 1, Deleted: 1},
					Other: store.LineCounts{Added: tc.wantOtherAdded}}}
			}
			if got := runForIssue(t, env.runs(), 97).ChangeSizes; !reflect.DeepEqual(got, want) {
				t.Errorf("sizes = %+v, want %+v", got, want)
			}
			if logs := logText(env.logs); strings.Contains(logs, "change size unavailable") != tc.missing {
				t.Errorf("logs = %s", logs)
			}
		})
	}
}
