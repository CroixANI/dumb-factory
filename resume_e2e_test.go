package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/delivery"
	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

//go:embed testdata/resume-config.json
var resumeConfigJSON string

//go:embed testdata/legacy-escalation.md
var legacyEscalationMarkdown string

func TestResumeLegacy116CLIEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("full CLI recovery runs nightly and before release")
	}
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux isolated XDG state")
	}
	t.Run("running owner", func(t *testing.T) {
		f := newResumeE2E(t)
		f.configureResumeSlots()
		owner := f.start("owner")
		f.waitForOwner(owner)
		f.assertLockHeld()
		accepted := f.run(exitOK, "disposition=accepted")
		requireResumeE2EText(t, accepted, "pr=116", "expected_sha="+f.original)
		request := regexp.MustCompile(`request_id=([a-f0-9]{32}-[0-9]+)`).FindStringSubmatch(accepted)
		if len(request) != 2 || strings.Contains(accepted, "completed") {
			t.Fatalf("want admission-only report with request ID, got %s", accepted)
		}
		f.waitForFix()
		waitForResumeE2E(t, "reserved resume slot", func() bool {
			s, err := f.store.ReadState()
			return err == nil && s.PID == owner.cmd.Process.Pid && s.Slots == 1 && s.BusySlots == 1 &&
				len(s.SlotActivity) == 1 && s.SlotActivity[0].Kind == store.KindResume && s.SlotActivity[0].IssueNumber == 97
		})
		f.run(exitFailure, "disposition=busy")
		f.assertNoWrites()
		f.openIndependentIssue()
		f.releaseFix()
		waitForResumeE2E(t, "verified Ready and merge monitoring", func() bool {
			s, err := f.store.ReadState()
			return err == nil && len(s.SlotActivity) == 1 && s.SlotActivity[0].Stage == store.StageWaitingMerge &&
				strings.Contains(readResumeE2E(t, owner.log), "reason=ready")
		})
		f.run(exitFailure, "disposition=busy")
		f.assertLockHeld()
		head := f.assertReady()
		f.assertTelemetry(request[1], head)
		assertClaudeLimits(t, f.dir, 15, `<span>5h 15%</span>`)
		f.finishResumeSlots(owner, nil, []string{"developer #98", "developer #99"})
		owner.stop(t)
		f.assertStopped()
		var worked, waited int64
		for _, hours := range f.recordedSlotHours() {
			for _, hour := range hours {
				worked += hour.WorkingNS
				waited += hour.WaitingNS
			}
		}
		if worked <= 0 || waited <= 0 {
			t.Errorf("accepted resume recorded %d ns working and %d ns waiting for merge", worked, waited)
		}
	})

	t.Run("running owner with PR limit", func(t *testing.T) {
		f := newResumeE2E(t)
		setOpenIssuePRLimit(t, f.dir, 2)
		f.configureResumeSlots()
		owner := f.start("owner")
		f.waitForOwner(owner)
		f.run(exitOK, "disposition=accepted")
		f.waitForFix()
		f.openIndependentIssue()
		f.releaseFix()
		f.waitForHeldIssue(owner, resumeE2EIndependent)
		waitForSlotsE2E(t, "blocked dependency with a free slot", func() bool {
			output := readResumeE2E(t, owner.log)
			_, after, _ := strings.Cut(output, fmt.Sprintf(`msg="issue held after failure until restart" slot=1 issue=%d`, resumeE2EIndependent))
			return strings.Contains(after, fmt.Sprintf(`msg="skipping blocked issue" issue=%d `, resumeE2EDependent))
		})
		waitForResumeE2E(t, "Ready PR waiting outside the slot", func() bool {
			s, err := f.store.ReadState()
			return err == nil && s.BusySlots == 0 && len(s.Waiting) == 1 &&
				s.Waiting[0].IssueNumber == 97 && s.Waiting[0].PRURL == resumeE2EURL
		})
		f.run(exitFailure, "disposition=busy")
		f.assertReady("developer #99")
		f.finishResumeSlots(owner, []string{"developer #99"}, []string{"developer #98"})
		owner.stop(t)
		f.assertStopped()
	})

	t.Run("foreground after restart", func(t *testing.T) {
		f := newResumeE2E(t)
		setOpenIssuePRLimit(t, f.dir, 2)
		previous := f.start("previous-owner")
		f.waitForOwner(previous)
		f.assertLockHeld()
		f.assertNoWrites()
		previous.stop(t)
		f.assertStopped()
		ownerTime := f.recordedSlotHours()
		ownerCalls := len(f.operations("gh-operations"))
		assertResumeCLIAbsent(t, resumeE2ERecordPath(f.dir))
		if calls := f.operations("harness-calls"); len(calls) != 0 {
			t.Fatalf("startup resumed the Draft without operator intent: %v", calls)
		}

		editCLIConfig(t, f.dir, func(cfg *config.Config) {
			cfg.ProviderLimits = &config.ProviderLimitsConfig{Providers: []string{config.ProviderCodex}}
		})
		codexCalled := filepath.Join(f.dir, "codex-called")
		testcmd.Install(t, filepath.Join(f.dir, "bin", "codex"), "touch", codexCalled)
		writeCLIFile(t, f.dir, "hold-ready-response", "", 0o600)
		foreground := f.start("foreground", "resume", "--pr", "116")
		f.waitForFix()
		f.assertLockHeld()
		f.assertNoWrites()
		f.releaseFix()
		waitForResumeE2E(t, "Ready applied with response withheld", func() bool {
			var gh resumeE2EGitHub
			readResumeE2EJSON(t, filepath.Join(f.dir, "github.json"), &gh)
			return !gh.Draft
		})
		f.assertLockHeld()
		foreground.force(t)
		requireResumeE2EText(t, foreground.result(t, exitFailure), "disposition=canceled")
		f.assertStopped()

		var pending store.ReviewRecord
		readResumeE2EJSON(t, resumeE2ERecordPath(f.dir), &pending)
		journal := pending.LegacyPromotion
		if pending.Phase != store.ReviewPhaseVerdict || pending.Round != 2 || journal == nil ||
			journal.ReadyAt == nil || journal.RemovalEventID != "LE_removed" {
			t.Fatalf("no pending Ready journal after interruption: %+v", pending)
		}
		output := f.run(exitOK, "disposition=completed")
		requireResumeE2EText(t, output, "completed through verified Ready", "pr=116", "expected_sha="+pending.HeadSHA)
		if strings.Contains(output, "request_id=") || strings.Contains(output, "accepted by running scheduler") {
			t.Fatalf("foreground reported admission: %s", output)
		}
		f.assertStopped()
		head := f.assertReady()
		f.assertTelemetry("", head)
		assertClaudeLimits(t, f.dir, 15, `<span>5h 15%</span>`)
		assertDailyClaudeUsage(t, f.dir)
		assertResumeCLIAbsent(t, codexCalled)
		f.run(exitFailure, "disposition=refused")
		f.assertReady()
		f.assertStopped()
		if got := f.recordedSlotHours(); !reflect.DeepEqual(got, ownerTime) {
			t.Errorf("standalone resume changed factory and slot time from %+v to %+v", ownerTime, got)
		}
		after := f.operations("gh-operations")[ownerCalls:]
		for _, kind := range []string{"discovery", "open-pulls"} {
			if slices.Contains(after, kind) {
				t.Fatalf("standalone resume invoked %s: %v", kind, after)
			}
		}
	})
}

type resumeE2E struct {
	t                                     *testing.T
	dir, checkout, remote, original, main string
	binary                                string
	env                                   []string
	store                                 *store.Store
	initial                               resumeE2EGitHub
	processTimeout                        time.Duration
}

func (f *resumeE2E) recordedSlotHours() map[string][]store.DailyHour {
	f.t.Helper()
	file, err := store.ReadDaily(f.store.DailyPath())
	if err != nil {
		f.t.Fatal(err)
	}
	hours := map[string][]store.DailyHour{}
	for _, day := range file.Days {
		if len(day.Hours) > 0 {
			hours[day.Day] = day.Hours
		}
	}
	return hours
}

func newResumeE2E(t *testing.T) *resumeE2E {
	t.Helper()
	f := newDeliveryE2E(t, resumeConfigJSON, func(f *resumeE2E, at time.Time) {
		gittest.Git(t, f.checkout, false, "switch", "-c", resumeE2EBranch)
		gittest.WriteFile(t, f.checkout, "implementation.txt", "The initial implementation.\n")
		f.original = gittest.CommitAll(t, f.checkout, "Implement issue #97")
		gittest.Git(t, f.checkout, false, "push", "--set-upstream", "origin", resumeE2EBranch)
		gittest.Git(t, f.checkout, false, "switch", "main")
		review := readResumeE2E(t, "internal/delivery/testdata/legacy-116-review.md")
		f.initial = resumeE2EGitHub{
			Branch: resumeE2EBranch, Labels: []string{"agent:claude", resumeE2EHold, "keep-me"}, Draft: true,
			Comments: []e2eJSON{
				resumeE2EComment("IC_1", strings.Replace(review, strings.Repeat("a", 40), f.original, 1), at.Add(2*time.Second)),
				resumeE2EComment("IC_2", legacyEscalationMarkdown, at.Add(3*time.Second)),
			},
			Timeline: []e2eJSON{
				resumeE2EEvent("LE_attribution", "LabeledEvent", "agent:claude", at.Add(time.Second)),
				resumeE2EEvent("LE_1", "LabeledEvent", resumeE2EHold, at.Add(4*time.Second)),
			},
		}
		writeResumeE2EJSON(t, filepath.Join(f.dir, "github.json"), f.initial)
	})
	testcmd.Install(t, filepath.Join(f.dir, "bin", "fake-developer"), "resume-peer", "developer")
	testcmd.Install(t, filepath.Join(f.dir, "bin", "fake-reviewer"), "resume-peer", "reviewer")
	return f
}

func newDeliveryE2E(t *testing.T, configJSON string, seed func(*resumeE2E, time.Time)) *resumeE2E {
	t.Helper()
	at := time.Date(2000, 1, 1, 10, 0, 0, 0, time.UTC)
	gitDate := at.Format(time.RFC3339)
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_AUTHOR_DATE", gitDate)
	t.Setenv("GIT_COMMITTER_DATE", gitDate)
	clone, remote := gittest.NewOriginClone(t)
	dir := filepath.Dir(remote)
	f := &resumeE2E{t: t, dir: dir, checkout: clone, remote: remote}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	gittest.WriteFile(t, clone, "skill.md", "Use the issue and check the existing branch.\n")
	gittest.WriteFile(t, clone, "review.md", "Review the checked-out change.\n")
	f.main = gittest.CommitAll(t, clone, "Configure fixture skills")
	gittest.Git(t, clone, false, "push", "origin", "main")
	seed(f, at)
	gittest.Git(t, clone, false, "remote", "set-url", "origin", "git@github.com:o/r.git")

	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(gitPath, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	testcmd.Install(t, filepath.Join(bin, "gh"), "resume-peer", "gh")
	testcmd.Install(t, filepath.Join(dir, "local-ssh"), "local-ssh")
	testcmd.Install(t, filepath.Join(remote, "hooks", "post-receive"), "post-receive")
	writeCLIFile(t, dir, "config.json", configJSON, 0o600)
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f.binary = testBinary
	f.env = []string{
		helperRunEnv + "=1", resumeE2EEnv + "=" + dir,
		"PATH=" + bin, "XDG_STATE_HOME=" + dir, "XDG_CACHE_HOME=" + dir, "XDG_DATA_HOME=" + dir,
		"TMPDIR=" + dir,
		"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_COUNT=0",
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_AUTHOR_DATE=" + gitDate,
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com", "GIT_COMMITTER_DATE=" + gitDate,
		"GIT_SSH=" + filepath.Join(dir, "local-ssh"), "GIT_SSH_VARIANT=simple", "GIT_ALLOW_PROTOCOL=ssh:file",
		"GORACE=atexit_sleep_ms=0",
	}
	f.store, err = store.Open(dir, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *resumeE2E) command(ctx context.Context, args ...string) *exec.Cmd {
	args = append([]string{"-test.run=^TestHelperProcessRun$", "--", "--config", filepath.Join(f.dir, "config.json"), "--debug"}, args...)
	cmd := exec.CommandContext(ctx, f.binary, args...)
	cmd.Dir, cmd.Env = f.checkout, f.env
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

func (f *resumeE2E) run(code int, want string) string {
	f.t.Helper()
	p := f.start("resume-client", "resume", "--pr", "116")
	output := p.result(f.t, code)
	requireResumeE2EText(f.t, output, want)
	return output
}

type resumeE2EProcess struct {
	cmd  *exec.Cmd
	log  string
	done chan struct{}
	err  error
}

func (f *resumeE2E) start(name string, args ...string) *resumeE2EProcess {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), max(f.processTimeout, 45*time.Second))
	logFile, err := os.CreateTemp(f.dir, name+"-*.log")
	if err != nil {
		cancel()
		f.t.Fatal(err)
	}
	defer func() { _ = logFile.Close() }()
	p := &resumeE2EProcess{cmd: f.command(ctx, args...), log: logFile.Name(), done: make(chan struct{})}
	p.cmd.Stdout, p.cmd.Stderr = logFile, logFile
	if err := p.cmd.Start(); err != nil {
		cancel()
		f.t.Fatal(err)
	}
	go func() {
		p.err = p.cmd.Wait()
		close(p.done)
	}()
	f.t.Cleanup(func() {
		defer cancel()
		defer func() {
			if f.t.Failed() {
				f.t.Logf("%s CLI output:\n%s", name, readResumeE2E(f.t, p.log))
			}
		}()
		select {
		case <-p.done:
			return
		default:
			_ = p.cmd.Process.Signal(os.Interrupt)
		}
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
			cancel()
			<-p.done
		}
	})
	return p
}

func (p *resumeE2EProcess) stop(t *testing.T) {
	t.Helper()
	if err := p.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	p.result(t, exitOK)
}

func (p *resumeE2EProcess) force(t *testing.T) {
	t.Helper()
	if err := p.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	waitForResumeE2E(t, "first shutdown signal", func() bool {
		return strings.Contains(readResumeE2E(t, p.log), shutdownRequestedMessage)
	})
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
}

func (p *resumeE2EProcess) result(t *testing.T, code int) string {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(35 * time.Second):
		t.Fatalf("CLI did not exit: %s", readResumeE2E(t, p.log))
	}
	output := readResumeE2E(t, p.log)
	actual := 0
	if p.err != nil {
		var exit *exec.ExitError
		if !errors.As(p.err, &exit) {
			t.Fatalf("CLI: %v\n%s", p.err, output)
		}
		actual = exit.ExitCode()
	}
	if actual != code {
		t.Fatalf("CLI exited %d, want %d\n%s", actual, code, output)
	}
	return output
}

func waitForResumeE2E(t *testing.T, what string, condition func() bool) {
	t.Helper()
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for !condition() {
		select {
		case <-timer.C:
			t.Fatalf("timed out waiting for %s", what)
		case <-ticker.C:
		}
	}
}

func (f *resumeE2E) waitForOwner(owner *resumeE2EProcess) {
	f.t.Helper()
	waitForResumeE2E(f.t, "owner mailbox and claimed-issue discovery", func() bool {
		_, err := os.Stat(filepath.Join(f.repoState(), "resume-mailbox", "owner.json"))
		ops := f.operations("gh-operations")
		return err == nil && slices.Contains(ops, "discovery") && slices.Contains(ops, "open-pulls") &&
			strings.Contains(readResumeE2E(f.t, owner.log), "no workable open issues")
	})
}

func (f *resumeE2E) waitForFix() {
	f.t.Helper()
	path := filepath.Join(f.dir, "developer.json")
	waitForResumeE2E(f.t, "Developer dispatch", func() bool {
		_, err := os.Stat(path)
		return err == nil
	})
	var call resumeE2EHarnessCall
	readResumeE2EJSON(f.t, path, &call)
	requireResumeE2EText(f.t, call.Prompt, "Review fix (after review round 1/3)", "GitHub Issue #97", resumeE2EURL,
		"- [minor] `internal/example/service.go:42`: Wrap the error with the name of the operation.",
		"- [minor] `internal/example/service.go:77`: Close the response body on every path.",
		"- [minor] `README.md`: The new option is missing from the usage section.",
		"- [suggestion] `internal/example/service_test.go:15`: Add a table case for an empty input.",
		"- [suggestion] `general`: Consider documenting the retry limit.")
	f.assertHarnessHead(call, f.original, store.ReviewPhaseFix, 1)
	handoff := call.Record.ResumeHandoff
	if handoff == nil || handoff.EscalationCommentID != "IC_2" || handoff.LabelEventID != "LE_1" ||
		handoff.LegacyFix == nil || handoff.LegacyFix.ReviewCommentID != "IC_1" || handoff.LegacyFix.Label != resumeE2EHold {
		f.t.Fatalf("wrong adopted handoff: %+v", handoff)
	}
}

func (f *resumeE2E) releaseFix() {
	f.t.Helper()
	writeCLIFile(f.t, f.dir, "release-fix", "", 0o600)
}

func (f *resumeE2E) assertHarnessHead(call resumeE2EHarnessCall, head string, phase store.ReviewPhase, round int) {
	f.t.Helper()
	if call.Dir == f.checkout || !strings.HasPrefix(call.Dir, filepath.Join(f.dir, "dumb-factory", "o-r")+string(filepath.Separator)) ||
		call.Head != head || call.Branch != resumeE2EBranch {
		f.t.Fatalf("wrong harness checkout: %s at %s on %s", call.Dir, call.Head, call.Branch)
	}
	rec := call.Record
	if rec.Repository != resumeE2ERepo || rec.PR != 116 || rec.Issue != 97 || rec.Branch != resumeE2EBranch ||
		rec.HeadSHA != head || rec.Phase != phase || rec.Round != round || rec.MaxRounds != 3 {
		f.t.Fatalf("wrong checkpoint at harness dispatch: %+v", rec)
	}
}

func (f *resumeE2E) assertReady(otherCalls ...string) string {
	f.t.Helper()
	git := func(dir string, args ...string) string { return gittest.Git(f.t, dir, false, args...) }
	ref := "refs/heads/" + resumeE2EBranch
	head := git(f.remote, "rev-parse", ref)
	if head == f.original || git(f.remote, "rev-parse", head+"^") != f.original ||
		git(f.remote, "rev-parse", "refs/heads/main") != f.main || git(f.checkout, "rev-parse", ref) != head ||
		git(f.remote, "show", head+":resume-fix.txt") != "The five review findings were addressed." {
		f.t.Fatal("remote must contain one fix commit on the original PR branch and unchanged main")
	}
	if attempts, updates := f.operations("push-attempts"), f.operations("pushed-refs"); !slices.Equal(attempts, []string{"push"}) ||
		!slices.Equal(updates, []string{fmt.Sprintf("%s %s %s", f.original, head, ref)}) {
		f.t.Fatalf("push attempts = %v, ref updates = %v", attempts, updates)
	}
	if got := git(f.checkout, "rev-parse", "refs/dumb-factory/preserved/resume-fix-"+head); got != head {
		f.t.Fatalf("preserved fix ref at %s, want %s", got, head)
	}
	var review resumeE2EHarnessCall
	readResumeE2EJSON(f.t, filepath.Join(f.dir, "reviewer.json"), &review)
	requireResumeE2EText(f.t, review.Prompt, "Review round 2/3", "GitHub Issue #97", resumeE2EURL, resumeE2EBranch)
	f.assertHarnessHead(review, head, store.ReviewPhaseReview, 2)
	if calls := f.operations("harness-calls"); !slices.Equal(calls, append([]string{"developer", "reviewer"}, otherCalls...)) {
		f.t.Fatalf("harness invocations = %v", calls)
	}
	var gh resumeE2EGitHub
	readResumeE2EJSON(f.t, filepath.Join(f.dir, "github.json"), &gh)
	if gh.Draft || !slices.Equal(gh.Labels, []string{"agent:claude", "keep-me"}) || len(gh.Comments) != 3 ||
		len(gh.Timeline) != 4 || gh.Timeline[0]["id"] != "LE_attribution" || gh.Timeline[1]["id"] != "LE_1" ||
		gh.Timeline[2]["id"] != "LE_removed" || gh.Timeline[3]["id"] != "RE_ready" {
		f.t.Fatalf("wrong final GitHub state: %+v", gh)
	}
	for i, old := range f.initial.Comments {
		if gh.Comments[i]["id"] != old["id"] || gh.Comments[i]["body"] != old["body"] {
			f.t.Fatalf("original comment changed: %v", gh.Comments[i])
		}
	}
	marker := delivery.ReviewMarker{Kind: delivery.ReviewMarkerReview, Repo: resumeE2ERepo, PR: 116, HeadSHA: head, Round: 2}
	wantBody, err := delivery.MarkReviewBody(renderResponse("resume-approval.md", map[string]any{
		"Head": head, "Summary": resumeE2EApproval,
	}), marker)
	if err != nil || gh.Comments[2]["body"] != wantBody {
		f.t.Fatalf("wrong published approval: %v, want %q (%v)", gh.Comments[2]["body"], wantBody, err)
	}
	if ops := f.mutations(); !slices.Equal(ops, []string{"comment", "remove-hold", "ready"}) {
		f.t.Fatalf("external writes = %v", ops)
	}
	if !slices.Contains(f.operations("gh-operations"), "ready-readback") {
		f.t.Fatal("no Ready timeline readback")
	}
	assertResumeCLIAbsent(f.t, resumeE2ERecordPath(f.dir))
	worktrees := git(f.checkout, "worktree", "list", "--porcelain")
	if strings.Count(worktrees, "worktree ") != 1 || !strings.Contains(worktrees, "branch refs/heads/main") {
		f.t.Fatalf("unexpected worktree registrations: %s", worktrees)
	}
	var fix resumeE2EHarnessCall
	readResumeE2EJSON(f.t, filepath.Join(f.dir, "developer.json"), &fix)
	assertResumeCLIAbsent(f.t, fix.Dir)
	assertResumeCLIAbsent(f.t, review.Dir)
	return head
}

func (f *resumeE2E) assertTelemetry(request, head string) {
	f.t.Helper()
	var runs []store.RunSummary
	var accepted, outcomes []store.ResumeEvent
	wantRuns := 1
	if request == "" {
		wantRuns = 2
	}
	waitForResumeE2E(f.t, "resume telemetry", func() bool {
		ids, err := f.store.RunIDs()
		if err != nil || len(ids) != wantRuns {
			return false
		}
		runs, accepted, outcomes = nil, nil, nil
		for _, id := range ids {
			sum, err := f.store.ReadSummary(id)
			if err != nil {
				return false
			}
			log, err := f.store.ReadEvents(id)
			if err != nil {
				return false
			}
			runs = append(runs, sum)
			for _, event := range log.Events {
				if event.Resume == nil {
					continue
				}
				switch event.Type {
				case store.EventResumeAccepted:
					accepted = append(accepted, *event.Resume)
				case store.EventResumeOutcome:
					outcomes = append(outcomes, *event.Resume)
				}
			}
		}
		return len(outcomes) >= wantRuns
	})
	for _, sum := range runs {
		if sum.Kind != store.KindResume || sum.Slot != 1 || sum.IssueNumber != 97 ||
			sum.PRURL != resumeE2EURL || sum.Branch != resumeE2EBranch {
			f.t.Fatalf("wrong resume summary: %+v", sum)
		}
	}
	ready := store.ResumeEvent{RequestID: request, PR: 116, HeadSHA: head, Step: "promote", Round: 2, Reason: "ready"}
	if request == "" {
		canceled := ready
		canceled.Reason = "canceled"
		if len(accepted) != 0 || !slices.Contains(outcomes, canceled) || !slices.Contains(outcomes, ready) ||
			len(outcomes) != 2 || !slices.ContainsFunc(runs, func(sum store.RunSummary) bool {
			return sum.Stage == store.StageCompleted && sum.Status == store.StatusSucceeded
		}) {
			f.t.Fatalf("foreground telemetry: admission = %+v, outcomes = %+v, runs = %+v", accepted, outcomes, runs)
		}
		return
	}
	start := store.ResumeEvent{RequestID: request, PR: 116, HeadSHA: f.original, Step: "fix", Round: 1, Reason: "accepted"}
	if !slices.Equal(accepted, []store.ResumeEvent{start}) || !slices.Equal(outcomes, []store.ResumeEvent{ready}) ||
		runs[0].Stage != store.StageWaitingMerge || runs[0].Status != store.StatusRunning {
		f.t.Fatalf("scheduled telemetry: admission = %+v, outcomes = %+v, run = %+v", accepted, outcomes, runs[0])
	}
}

func (f *resumeE2E) repoState() string { return filepath.Join(f.dir, "dumb-factory", "o", "r") }

func resumeE2ERecordPath(dir string) string {
	return filepath.Join(dir, "dumb-factory", "o", "r", "review-records", "pr-116.json")
}

func (f *resumeE2E) assertLockHeld() {
	f.t.Helper()
	lock, err := store.AcquireRepoLock(f.dir, "o", "r")
	if lock != nil {
		_ = lock.Release()
	}
	if !errors.Is(err, store.ErrRepoLocked) {
		f.t.Fatalf("expected CLI process to own repository, acquire = %v", err)
	}
}

func (f *resumeE2E) assertStopped() {
	f.t.Helper()
	lock, err := store.AcquireRepoLock(f.dir, "o", "r")
	if err != nil {
		f.t.Fatalf("CLI did not release repository: %v", err)
	}
	if err := lock.Release(); err != nil {
		f.t.Fatal(err)
	}
	assertResumeCLIAbsent(f.t, filepath.Join(f.repoState(), "resume-mailbox", "owner.json"))
	runtimeDir := filepath.Join(f.dir, "dumb-factory", "o-r")
	if entries, err := os.ReadDir(runtimeDir); !errors.Is(err, os.ErrNotExist) && (err != nil || len(entries) != 0) {
		f.t.Fatalf("runtime retained: %v, %v", entries, err)
	}
	state, err := f.store.ReadState()
	if err != nil || state.Status != store.ProcessStopped || state.BusySlots != 0 {
		f.t.Fatalf("shutdown state = %+v, %v", state, err)
	}
}

func (f *resumeE2E) assertNoWrites() {
	f.t.Helper()
	if ops, pushes := f.mutations(), f.operations("push-attempts"); len(ops) != 0 || len(pushes) != 0 {
		f.t.Fatalf("unexpected external writes before the fix was released: gh %v, pushes %v", ops, pushes)
	}
}

func (f *resumeE2E) mutations() []string {
	var writes []string
	for _, op := range f.operations("gh-operations") {
		switch op {
		case "create", "add-label", "comment", "remove-hold", "ready", "unexpected":
			writes = append(writes, op)
		}
	}
	return writes
}

func (f *resumeE2E) operations(name string) []string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		f.t.Fatal(err)
	}
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func requireResumeE2EText(t *testing.T, text string, want ...string) {
	t.Helper()
	for _, part := range want {
		if !strings.Contains(text, part) {
			t.Fatalf("missing %q in:\n%s", part, text)
		}
	}
}

func readResumeE2E(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
