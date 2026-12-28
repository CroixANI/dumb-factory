package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func holdFixture(c testcmd.Command) {
	testcmd.Write(c.File("holding"), "")
	for deadline := time.Now().Add(30 * time.Second); !testcmd.Exists(c.File("release")); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			panic("fixture was not released")
		}
	}
}

func drainCoder(c testcmd.Command) int {
	prompt := c.Input()
	_, rest, _ := strings.Cut(prompt, "has already checked out ")
	branch, _, _ := strings.Cut(rest, ". Edit files")
	testcmd.Write(os.Getenv("FIXTURE_EVENTS")+".branch", branch)
	testcmd.Append(c.File("turns"), "turn\n")
	if c.Data[0] != "unheld" {
		holdFixture(c)
	}
	status, file := "success", "drain.txt"
	switch c.Data[0] {
	case "failed":
		status = "failed"
	case "conflict":
		file = "shared.txt"
	}
	testcmd.Write(file, "drained\n")
	files := fmt.Sprintf("[%q]", file)
	if status == "failed" {
		files = "[]"
	}
	fmt.Printf(`{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":%q,"branch":%q,"prUrl":null,"prTitle":"Drain the queue","summary":"done","files":%s}}`+"\n",
		status, branch, files)
	return 0
}

type drainEnv struct {
	*matrixEnv
	t             *testing.T
	w             *issueWorker
	bin           string
	recs          *store.ReviewRecords
	logs          *syncBuffer
	beforeRelease func()
}

func newDrainEnv(t *testing.T, coder string, reviewer bool) *drainEnv {
	t.Helper()
	e := newMatrixEnv(t, matrixCell{}, "", reviewer)
	bin := t.TempDir()
	d := &drainEnv{matrixEnv: e, t: t, bin: bin, logs: &syncBuffer{}}
	if coder == "acp" {
		e.cfg.Coder = config.AgentConfig{Provider: "agy", Binary: testcmd.Install(t, filepath.Join(bin, "agy"), "retained-coder", "hold")}
	} else {
		e.cfg.Coder = config.AgentConfig{Provider: "claude", Binary: testcmd.Install(t, filepath.Join(bin, "coder"), "drain-coder", coder)}
	}
	if reviewer {
		e.cfg.Reviewer.Binary = testcmd.Install(t, filepath.Join(bin, "reviewer"), "drain-reviewer")
	}
	lock, err := store.AcquireRepoLock(t.TempDir(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Release() })
	if d.recs, err = lock.ReviewRecords(); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(d.logs, nil))
	d.w = &issueWorker{cfg: e.cfg, repoRoot: e.repo, logDir: e.logDir, wm: e.wm, logger: logger, registry: e.registry, records: d.recs}
	if coder == "acp" {
		d.w.coderACP = acp.NativeCommand
	}
	return d
}

func (d *drainEnv) run() Result {
	d.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c := shutdown.New(ctx)
	go func() {
		for !testcmd.Exists(filepath.Join(d.bin, "holding")) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
		c.Stop()
		if d.beforeRelease != nil {
			d.beforeRelease()
		}
		testcmd.Write(filepath.Join(d.bin, "release"), "")
	}()
	res := d.w.run(c.Execution(), 1, *d.issue())
	if !c.Stopping() || c.Execution().Err() != nil {
		d.t.Fatalf("the controller left the drain: stopping %v, execution %v", c.Stopping(), c.Execution().Err())
	}
	return res
}

func (d *drainEnv) branch() string {
	return strings.TrimSpace(d.read(d.events + ".branch"))
}

func (d *drainEnv) requireLog(parts ...string) {
	d.t.Helper()
	text := logText(d.logs)
	for _, part := range parts {
		if !strings.Contains(text, part) {
			d.t.Fatalf("missing %q in the log:\n%s", part, text)
		}
	}
}

func (d *drainEnv) requireNoReview() {
	d.t.Helper()
	if testcmd.Exists(filepath.Join(d.bin, "reviews")) || strings.Contains(logText(d.logs), "starting PR review") {
		d.t.Fatalf("a review started after the first step:\n%s", logText(d.logs))
	}
}

func (d *drainEnv) requireUndelivered(result Result, want Result) {
	d.t.Helper()
	if result != want || d.created() != "" {
		d.t.Fatalf("result %v, want %v; pr create = %q", result, want, d.created())
	}
	branch := d.branch()
	if branch == "" {
		d.t.Fatal("the coder saw no branch")
	}
	d.requireLog("result not delivered during shutdown", "worktree="+d.dir, "branch="+branch)
	d.requireNoReview()
	if _, err := d.recs.Load(9); !errors.Is(err, store.ErrReviewRecordMissing) {
		d.t.Fatalf("review record of an unpublished result: %v", err)
	}
}

func TestDrainPublishesDraftWithPendingReview(t *testing.T) {
	for _, coder := range []string{"success", "acp"} {
		t.Run(coder, func(t *testing.T) {
			d := newDrainEnv(t, coder, true)
			if got := d.run(); got != ResultCanceled {
				t.Fatalf("result %v, want stopped by shutdown", got)
			}
			if !strings.Contains(d.created(), "--draft") || !strings.Contains(d.read(d.gh), "--add-label agent:") {
				t.Fatalf("no attributed Draft PR: %s", d.read(d.gh))
			}
			d.requireNoReview()
			branch := d.branch()
			head := gitFixture(t, d.remote, "rev-parse", "refs/heads/"+branch)
			rec, err := d.recs.Load(9)
			if err != nil {
				t.Fatal(err)
			}
			if rec.Repository != "o/r" || rec.Issue != matrixIssue || rec.PR != 9 || rec.Branch != branch || rec.HeadSHA != head ||
				rec.Round != 1 || rec.MaxRounds != config.DefaultMaxReviewRounds || rec.Phase != store.ReviewPhaseReview ||
				rec.Verdict != nil || len(rec.Effects) != 0 || !rec.Interim || rec.Escalation != nil ||
				!rec.UnstartedReview || rec.Coverage != store.ReviewCoverageIntentsV1 {
				t.Fatalf("pending review record = %+v", rec)
			}
			d.requireLog("Draft PR published during shutdown; run resume --pr to start its review", "pr_url="+testPRURL)
			if d.registry.watched(testPRURL) {
				t.Fatal("the slot kept the Draft PR")
			}
			if testcmd.Exists(d.dir) {
				t.Fatalf("worktree of a delivered result retained: %s", d.dir)
			}
		})
	}
}

func TestDrainPublishesPRWithoutReviewer(t *testing.T) {
	d := newDrainEnv(t, "success", false)
	if got := d.run(); got != ResultCanceled {
		t.Fatalf("result %v, want stopped by shutdown", got)
	}
	create := d.created()
	if create == "" || strings.Contains(create, "--draft") || !strings.Contains(create, fmt.Sprintf("Closes #%d", matrixIssue)) {
		t.Fatalf("pr create = %q, want a normal PR that closes the issue", create)
	}
	if _, err := d.recs.Load(9); !errors.Is(err, store.ErrReviewRecordMissing) {
		t.Fatalf("review record without a reviewer: %v", err)
	}
	d.requireLog("PR published during shutdown; it waits for human review")
	if strings.Contains(logText(d.logs), "PR wait completed") {
		t.Fatalf("merge monitoring started during the drain:\n%s", logText(d.logs))
	}
}

func TestDrainDraftWithoutSavedRecordNeedsManualHandling(t *testing.T) {
	d := newDrainEnv(t, "success", true)
	earlier, err := d.recs.Save(store.ReviewRecord{
		Repository: "o/r", Issue: matrixIssue, PR: 9, Branch: "earlier-branch", HeadSHA: strings.Repeat("b", 40),
		Round: 2, MaxRounds: 3, Phase: store.ReviewPhaseReview, Interim: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := d.run(); got != ResultEscalated {
		t.Fatalf("result %v, want escalation", got)
	}
	if !strings.Contains(d.created(), "--draft") {
		t.Fatalf("the Draft that claims the issue was not published: %q", d.created())
	}
	d.requireNoReview()
	d.requireLog("Draft PR published during shutdown needs manual handling: its review record was not saved",
		"pr_url="+testPRURL, "an earlier review record of this pull request exists and was left untouched")
	rec, err := d.recs.Load(9)
	if err != nil || rec.Revision != earlier.Revision || rec.Branch != "earlier-branch" {
		t.Fatalf("earlier record changed: %+v, %v", rec, err)
	}
}

func TestDrainWithoutRecordsNeedsManualHandling(t *testing.T) {
	d := newDrainEnv(t, "success", true)
	d.w.records = nil
	if got := d.run(); got != ResultEscalated || !strings.Contains(d.created(), "--draft") {
		t.Fatalf("result %v, pr create %q", got, d.created())
	}
	d.requireNoReview()
	d.requireLog("needs manual handling", "review records are unavailable")
}

func TestDrainKeepsUndeliveredResults(t *testing.T) {
	t.Run("failed push", func(t *testing.T) {
		d := newDrainEnv(t, "success", true)
		t.Setenv("FIXTURE_PUSH_FAIL", "1")
		d.requireUndelivered(d.run(), ResultFailed)
		if got := gitFixture(t, d.repo, "show", d.branch()+":drain.txt"); got != "drained" {
			t.Fatalf("committed edit on the local branch = %q", got)
		}
		if out, err := gitFixtureErr(d.remote, "rev-parse", "--verify", "refs/heads/"+d.branch()); err == nil {
			t.Fatalf("declined push reached the remote: %s", out)
		}
	})
	t.Run("conflict with main", func(t *testing.T) {
		d := newDrainEnv(t, "conflict", true)
		d.beforeRelease = func() {
			writeFixture(t, d.repo, "shared.txt", "main moved\n")
			gitFixture(t, d.repo, "commit", "-qam", "main moves again")
			gitFixture(t, d.repo, "push", "-q", "origin", "main")
		}
		d.requireUndelivered(d.run(), ResultCanceled)
		d.requireLog("conflict repair not started: stopped by shutdown")
		if turns := strings.Count(d.read(filepath.Join(d.bin, "turns")), "turn"); turns != 1 {
			t.Fatalf("coder turns = %d, want only the implementation", turns)
		}
		if strings.Contains(d.read(d.events), "## Merge conflict repair") {
			t.Fatal("a repair turn started after the first step")
		}
		if got := gitFixture(t, d.repo, "show", d.branch()+":shared.txt"); got != "drained" {
			t.Fatalf("committed edit on the local branch = %q", got)
		}
	})
	t.Run("failed turn keeps edits", func(t *testing.T) {
		d := newDrainEnv(t, "failed", true)
		d.requireUndelivered(d.run(), ResultFailed)
		d.requireLog("retained coder edits for manual recovery")
		if got := strings.TrimSpace(d.read(filepath.Join(d.dir, "drain.txt"))); got != "drained" {
			t.Fatalf("uncommitted edit in the retained worktree = %q", got)
		}
	})
}

func TestResumeOfDrainRecordPublishesItsReview(t *testing.T) {
	f := newResumeStepFixture(t)
	in := retarget(decisionInputAt(t, store.ReviewPhaseReview, "", 1, f.head))
	in.Record, in.RecordErr = store.ReviewRecord{}, store.ErrReviewRecordMissing
	e := newAuthEnv(t, in)
	e.cfg = f.step.Config
	if reason := newReviewCheckpoint(e.recs, 97, rsPR, rsBranch, discardLogger()).pendingReview(3, f.head); reason != "" {
		t.Fatal(reason)
	}
	k := &ckEnv{t: t, f: f, e: e}
	k.authorize()
	if k.az.Decision.Action != ResumeActionReview || k.az.Decision.Round != 1 {
		t.Fatalf("decision = %+v", k.az.Decision)
	}
	f.reviewer.results = []*runner.ReviewResult{approve()}
	wantOutcome(t, f.run(context.Background()), ResumeStepDone, "")
	after := k.record()
	key, err := ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: f.head, Round: 1, Kind: ReviewMarkerReview}.Key()
	if err != nil {
		t.Fatal(err)
	}
	want := []store.ReviewEffect{{Key: key, Kind: store.ReviewEffectComment, State: store.ReviewEffectAbsent, Round: 1, HeadSHA: f.head}}
	if after.Phase != store.ReviewPhaseVerdict || after.UnstartedReview || !reflect.DeepEqual(after.Effects, want) {
		t.Fatalf("record after the resumed review = %+v", after)
	}
	d, err := k.tryDecide()
	if err != nil || d.Action != ResumeActionPublishReview || d.Round != 1 {
		t.Fatalf("decision after the resumed review = %+v, %v; want publication of its comment", d, err)
	}
}

func TestDrainRecordStartsThePendingReviewOnResume(t *testing.T) {
	lock, err := store.AcquireRepoLock(t.TempDir(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Release() })
	recs, err := lock.ReviewRecords()
	if err != nil {
		t.Fatal(err)
	}
	in := atReview(t)
	c := newReviewCheckpoint(recs, in.Record.Issue, fmt.Sprintf("https://github.com/o/r/pull/%d", handoffPR), in.Record.Branch, discardLogger())
	if reason := c.pendingReview(3, strings.ToUpper(decA)); reason != "" {
		t.Fatal(reason)
	}
	if in.Record, err = recs.Load(handoffPR); err != nil {
		t.Fatal(err)
	}
	d, err := DecideResume(in)
	if err != nil {
		t.Fatal(err)
	}
	if d.Action != ResumeActionReview || d.Round != 1 || d.MaxRounds != 3 || d.HeadSHA != decA || d.Review != nil || d.Handoff != nil {
		t.Fatalf("decision = %+v, want the pending round 1 review of the published head", d)
	}
}
