package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func waitForArchiveMerge(ctx context.Context, repo string, pr github.ArchivePR, poll, minRetry time.Duration, logger *slog.Logger,
	registry *prRegistry, repair *publishedRepair,
) PROutcome {
	d := &Delivery{
		cfg: &config.Config{Repo: repo}, logger: logger, registry: registry, repair: repair,
		worker: &issueWorker{poll: poll, minRetry: minRetry},
	}
	return d.WaitArchiveMerge(ctx, pr)
}

func TestArchiveRepairEligibility(t *testing.T) {
	for _, tt := range []struct {
		name        string
		change      func(*github.PRSnapshot)
		published   bool
		wantAllowed bool
	}{
		{name: "attributed Ready PR", wantAllowed: true},
		{name: "missing attribution", change: func(s *github.PRSnapshot) { s.Labels = nil }},
		{name: "empty agent name", change: func(s *github.PRSnapshot) { s.Labels = []string{"agent: "} }},
		{name: "incomplete labels", change: func(s *github.PRSnapshot) { s.LabelsComplete = false }},
		{name: "draft", change: func(s *github.PRSnapshot) { s.IsDraft = true }},
		{name: "unknown draft status", change: func(s *github.PRSnapshot) { s.DraftKnown = false }},
		{name: "manual hold", change: func(s *github.PRSnapshot) { s.Labels = append(s.Labels, needsHumanReviewLabel) }},
		{name: "operational stop", change: func(s *github.PRSnapshot) { s.Labels = append(s.Labels, automationStoppedLabel) }},
		{name: "closed", change: func(s *github.PRSnapshot) { s.State = "CLOSED" }},
		{name: "host publication without attribution", published: true, wantAllowed: true,
			change: func(s *github.PRSnapshot) { s.Labels = nil }},
		{name: "host publication with unavailable labels", published: true,
			change: func(s *github.PRSnapshot) { s.LabelsComplete = false }},
		{name: "host publication on hold", published: true,
			change: func(s *github.PRSnapshot) { s.Labels = []string{needsHumanReviewLabel} }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := github.PRSnapshot{State: "OPEN", DraftKnown: true, LabelsComplete: true, Labels: []string{"agent:claude"}}
			if tt.change != nil {
				tt.change(&s)
			}
			pr := github.ArchivePR{PublishedByHost: tt.published}
			if got := archiveRepairEligible(pr, s); got != tt.wantAllowed {
				t.Errorf("eligible = %v, want %v", got, tt.wantAllowed)
			}
		})
	}
}

type rejectingMerge struct{ err error }

func (rejectingMerge) AbortUntouched() error                    { return nil }
func (m rejectingMerge) Validate(context.Context) error         { return m.err }
func (m rejectingMerge) Commit(context.Context) (string, error) { return "", m.err }

func TestArchiveMonitorRechecksEscalationWrites(t *testing.T) {
	requireFullSuite(t)

	pr := testArchivePR(testPRURL, 2)
	const attributed = `[{"name":"agent:claude"}]`
	const held = `[{"name":"agent:claude"},{"name":"needs-human-review"}]`
	snapshotJSON := func(milestone int, labels string) string {
		return renderResponse("archive-conflict.json", map[string]any{
			"Number":    pr.Number,
			"URL":       pr.URL,
			"Branch":    pr.Branch,
			"Head":      pr.HeadSHA,
			"Milestone": milestone,
			"Labels":    labels,
		})
	}
	verified := snapshotJSON(2, attributed)
	for _, tt := range []struct {
		name         string
		duringRepair string
		afterComment string
		draft        bool
		mergeErr     error
		prepareErr   error
		wantReason   escalationReason
		wantCalls    string
	}{
		{name: "eligible for both writes", wantCalls: "pr view\npr view\npr comment\nlabel list\nlabel create\npr view\npr edit\n"},
		{name: "rejected edit", mergeErr: git.ErrRejectedEdits, wantReason: conflictEditsRejected, wantCalls: "pr view\npr view\npr comment\nlabel list\nlabel create\npr view\npr edit\n"},
		{name: "diverged branch", prepareErr: git.ErrBranchDiverged, wantReason: conflictLocalDiverged, wantCalls: "pr view\npr view\npr comment\nlabel list\nlabel create\npr view\npr edit\n"},
		{name: "manual hold added during repair", duringRepair: snapshotJSON(2, held), wantCalls: "pr view\npr view\n"},
		{name: "milestone changed during repair", duringRepair: snapshotJSON(3, attributed), wantCalls: "pr view\npr view\n"},
		{name: "attribution removed during repair", duringRepair: snapshotJSON(2, "[]"), wantCalls: "pr view\npr view\n"},
		{name: "attribution replaced during repair", duringRepair: snapshotJSON(2, `[{"name":"agent:codex"}]`), wantCalls: "pr view\npr view\n"},
		{name: "hold added after comment", afterComment: snapshotJSON(2, held), wantCalls: "pr view\npr view\npr comment\nlabel list\nlabel create\npr view\n"},
		{name: "attribution replaced after comment", afterComment: snapshotJSON(2, `[{"name":"agent:codex"}]`), wantCalls: "pr view\npr view\npr comment\nlabel list\nlabel create\npr view\n"},
		{name: "recovered Draft is observed until merge", draft: true, wantCalls: "pr view\npr view\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			testcmd.Install(t, filepath.Join(dir, "gh"), "archive-escalation-gh")
			calls := filepath.Join(dir, "calls")
			t.Setenv("PATH", dir)
			t.Setenv("ARCHIVE_CALLS", calls)
			t.Setenv("ARCHIVE_COMMENTED", filepath.Join(dir, "commented"))
			t.Setenv("ARCHIVE_VIEWED", filepath.Join(dir, "viewed"))
			t.Setenv("ARCHIVE_AFTER_COMMENT", tt.afterComment)
			initial, terminal := verified, ""
			wantOutcome, wantAttempts := PRClosed, 1
			if tt.draft {
				initial = strings.Replace(verified, `"isDraft":false`, `"isDraft":true`, 1)
				terminal = strings.Replace(verified, `"state":"OPEN"`, `"state":"MERGED"`, 1)
				wantOutcome, wantAttempts = PRMerged, 0
			}
			t.Setenv("ARCHIVE_SNAPSHOT", initial)
			t.Setenv("ARCHIVE_TERMINAL", terminal)
			e := newRepairEnv(pr.HeadSHA, pr.HeadSHA)
			e.coderBranch, e.publishedBranch = pr.Branch, pr.Branch
			if tt.mergeErr == nil {
				e.coderErr = errors.New("repair failed")
			}
			if tt.prepareErr != nil {
				wantAttempts = 0
			}
			e.onCoder = func(context.Context) {
				if tt.duringRepair != "" {
					t.Setenv("ARCHIVE_SNAPSHOT", tt.duringRepair)
				}
			}
			repair := &publishedRepair{
				repo:   "o/r",
				logger: discardLogger(),
				snapshot: func(context.Context, string, string) (github.PRSnapshot, error) {
					s := snap("CONFLICTING", "OPEN", pr.HeadSHA)
					s.HeadRefName, s.MilestoneNumber, s.Labels = pr.Branch, pr.MilestoneNumber, []string{"agent:claude"}
					return s, nil
				},
				prepare: func(context.Context, int, string) (string, string, func(), error) {
					return dir, pr.HeadSHA, func() {}, tt.prepareErr
				},
				newRepairer: func(_, _, prURL, _ string, _ taskPrompts, _ *slog.Logger) *conflictRepairer {
					r := e.repairer(prURL)
					r.branch = pr.Branch
					if tt.mergeErr != nil {
						r.beginMerge = func(context.Context, string, git.MergeCheck) (conflictMerge, error) {
							return rejectingMerge{tt.mergeErr}, nil
						}
					}
					r.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
						s, err := e.snapshot(ctx, repo, url)
						s.Labels = []string{"agent:claude"}
						return s, err
					}
					return r
				},
			}
			ctx, cancel := context.WithTimeout(context.Background(), minMonitorRetry+5*time.Second)
			defer cancel()
			if got := waitForArchiveMerge(ctx, "o/r", pr, time.Millisecond, time.Millisecond, discardLogger(), newPRRegistry(), repair); got != wantOutcome {
				t.Errorf("archive wait = %v, want %v", got, wantOutcome)
			}
			if len(e.coderPrompts) != wantAttempts || len(e.pushes) != 0 {
				t.Errorf("coder attempts = %d, pushes = %v, want %d attempts and no push", len(e.coderPrompts), e.pushes, wantAttempts)
			}
			if tt.wantReason != "" && !strings.Contains(testcmd.Read(filepath.Join(dir, "commented")), string(tt.wantReason)) {
				t.Errorf("escalation comment does not name %q", tt.wantReason)
			}
			raw, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(raw); got != tt.wantCalls {
				t.Errorf("GitHub calls = %q, want %q", got, tt.wantCalls)
			}
		})
	}
}

func TestWaitForArchiveMergeObservesExternalHead(t *testing.T) {
	requireProcessTier(t)
	pr := testArchivePR(testPRURL, 2)
	expected, external := pr.HeadSHA, publishedSHA(1)
	const attributed = `[{"name":"agent:claude"}]`
	const held = `[{"name":"agent:claude"},{"name":"needs-human-review"}]`
	const stopped = `[{"name":"agent:claude"},{"name":"automation-stopped"}]`
	snapshot := func(head, state, labels string) string {
		return renderResponse("archive-external-head.json", map[string]any{
			"Number": pr.Number,
			"URL":    pr.URL,
			"State":  state,
			"Branch": pr.Branch,
			"Head":   head,
			"Labels": labels,
		})
	}
	conflict := snapshot(external, "OPEN", attributed)
	rollback := snapshot(expected, "OPEN", attributed)
	const confirmRef = "api repos/o/r/git/ref/heads/spec%2Farchive-milestone-2\n"
	const writes = "pr view\npr comment\nlabel list\nlabel create\npr view\npr edit\n"
	for _, tc := range []struct {
		name, discovery, ref, initial, beforeComment, afterComment string
		wantCalls, reenter                                         string
		want                                                       PROutcome
		attempted                                                  bool
	}{
		{name: "external discovery", discovery: external, initial: conflict, wantCalls: "pr view\n" + writes + "pr view\n",
			want: PRClosed, reenter: snapshot(external, "OPEN", stopped), attempted: true},
		{name: "stale discovery", discovery: expected, initial: conflict, wantCalls: "pr view\n" + writes,
			want: PRClosed, attempted: true},
		{name: "hold after comment", discovery: external, initial: conflict, afterComment: snapshot(external, "OPEN", held),
			wantCalls: "pr view\npr view\npr comment\nlabel list\nlabel create\npr view\npr view\n", want: PRClosed, reenter: conflict, attempted: true},
		{name: "head changed before comment", discovery: external, initial: conflict, beforeComment: rollback,
			wantCalls: "pr view\npr view\n", want: PRClosed},
		{name: "head changed after comment", discovery: external, initial: conflict, afterComment: rollback,
			wantCalls: "pr view\npr view\npr comment\nlabel list\nlabel create\npr view\n", want: PRClosed, attempted: true},
		{name: "held external conflict", discovery: external, initial: snapshot(external, "OPEN", held),
			wantCalls: "pr view\n", want: PRCanceled},
		{name: "merged external head", discovery: external, initial: snapshot(external, "MERGED", attributed),
			wantCalls: "pr view\n", want: PRClosed},
		{name: "merged expected head", discovery: external, initial: snapshot(expected, "MERGED", attributed),
			wantCalls: "pr view\n", want: PRMerged},
		{name: "stale expected snapshot", discovery: expected, ref: external, initial: rollback,
			wantCalls: "pr view\n" + confirmRef, want: PRCanceled},
		{name: "confirmed rollback", discovery: expected, ref: expected, initial: rollback,
			wantCalls: "pr view\n" + confirmRef + writes, want: PRClosed, attempted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			testcmd.Install(t, filepath.Join(dir, "gh"), "archive-external-head-gh")
			calls := filepath.Join(dir, "calls")
			t.Setenv("PATH", dir)
			t.Setenv("ARCHIVE_CALLS", calls)
			t.Setenv("ARCHIVE_VIEWED", filepath.Join(dir, "viewed"))
			t.Setenv("ARCHIVE_COMMENTED", filepath.Join(dir, "commented"))
			t.Setenv("ARCHIVE_SNAPSHOT", tc.initial)
			t.Setenv("ARCHIVE_BRANCH_HEAD", tc.ref)
			before := tc.initial
			if tc.beforeComment != "" {
				before = tc.beforeComment
			}
			after := tc.initial
			if tc.afterComment != "" {
				after = tc.afterComment
			}
			t.Setenv("ARCHIVE_BEFORE_COMMENT", before)
			t.Setenv("ARCHIVE_AFTER_COMMENT", after)

			registry := newPRRegistry()
			state := registry.acquire(pr.URL)
			state.expectedHead, state.externalHead, state.externalHeadBranch = expected, external, pr.Branch
			registry.release(pr.URL)
			discovered := pr
			discovered.HeadSHA = tc.discovery
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if tc.want == PRCanceled {
				ctx, cancel = context.WithTimeout(ctx, time.Second)
				defer cancel()
			}
			if got := waitForArchiveMerge(ctx, "o/r", discovered, time.Minute, 0, discardLogger(), registry, nil); got != tc.want {
				t.Fatalf("archive wait = %v, want %v", got, tc.want)
			}
			state = registry.acquire(pr.URL)
			if state.expectedHead != expected || state.externalHeadReported != tc.attempted {
				t.Errorf("unexpected repair state: %+v", state)
			}
			registry.release(pr.URL)
			if tc.reenter != "" {
				t.Setenv("ARCHIVE_AFTER_COMMENT", tc.reenter)
				if got := waitForArchiveMerge(ctx, "o/r", discovered, time.Minute, 0, discardLogger(), registry, nil); got != PRClosed {
					t.Errorf("archive wait after report = %v, want escalation", got)
				}
			}
			raw, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(raw); got != tc.wantCalls {
				t.Errorf("GitHub calls = %q, want %q", got, tc.wantCalls)
			}
		})
	}
}

func TestBuildArchivePrompt(t *testing.T) {
	dir := t.TempDir()
	skill := filepath.Join(dir, ".agents", "skills", "archive-milestone")
	if err := os.MkdirAll(skill, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("ARCHIVE SKILL"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.December, 29, 23, 59, 59, 0, time.Local)
	input := []string{"b", "a"}
	render, err := buildArchivePrompt(discardLogger(), &config.Config{}, dir, completeMilestone(), input, now)
	if err != nil {
		t.Fatal(err)
	}
	got := render.prompt
	for _, want := range []string{
		"ARCHIVE SKILL", "## Milestone #2", "**Title:** release/0.0.3",
		"spec/archive-milestone-2", "**Date:** 2026-12-29", "`openspec/changes/a/`", "`openspec/changes/b/`",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("prompt missing %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "`openspec/changes/a/`") > strings.Index(got, "`openspec/changes/b/`") {
		t.Errorf("prompt does not list the sorted selection:\n%s", got)
	}
	want := archiveAssignment{date: "2026-12-29", changes: []string{"a", "b"}}
	if !reflect.DeepEqual(render.assignment, want) || !slices.Equal(input, []string{"b", "a"}) {
		t.Errorf("assignment = %+v, input = %v; want %+v and the input unchanged", render.assignment, input, want)
	}
	if _, err := buildArchivePrompt(discardLogger(), &config.Config{ArchiveSkill: "missing.md"}, dir, completeMilestone(), nil, now); err == nil {
		t.Error("expected error for missing skill file")
	}
}

func archiveLoop(gate *providerGate, coder runner.Coder, dir string, resume ArchiveResumeFunc) archiveCoderLoop {
	return archiveCoderLoop{
		gate:     gate,
		coder:    gatedCoder{gate: gate, inner: coder, provider: "claude", role: roleArchive},
		provider: "claude",
		dir:      dir,
		logger:   discardLogger(),
		build: func(changes []string) (archiveRender, error) {
			return archiveRender{prompt: "archive " + strings.Join(changes, ","), assignment: archiveAssignment{date: "test-date", changes: changes}}, nil
		},
		resume:  resume,
		collect: fakeImplementationSnapshot,
	}
}

func TestArchiveCoderLoopResumesInRetainedWorktree(t *testing.T) {
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
	gate := newProviderGate(pc, nil, false, "claude", discardLogger())
	dir := t.TempDir()
	partial := filepath.Join(dir, "partial.md")
	coder := &scriptedCoder{step: func(n int, _, _ string) (*runner.CoderResult, error) {
		if n == 1 {
			if err := os.WriteFile(partial, []byte("moved\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return nil, quotaErr(time.Now().Add(30 * time.Millisecond))
		}
		if _, err := os.Stat(partial); err != nil {
			t.Errorf("partial archive edit lost before resume: %v", err)
		}
		return success()
	}}
	var rechecks atomic.Int32
	loop := archiveLoop(gate, coder, dir, func(context.Context) (ArchiveResumePlan, error) {
		rechecks.Add(1)
		return ArchiveResumePlan{Changes: []string{"a", "late"}}, nil
	})
	res, err := loop.run(context.Background(), []string{"a"})
	if err != nil || res.resp == nil || res.resp.Status != "success" || res.openPR.Number != 0 {
		t.Fatalf("run = %+v, %v", res, err)
	}
	if coder.calls() != 2 || rechecks.Load() != 1 {
		t.Fatalf("coder calls = %d, rechecks = %d; want 2 and 1", coder.calls(), rechecks.Load())
	}
	if strings.Contains(coder.prompts[0], "Resuming after a provider quota pause") {
		t.Error("first attempt used the continuation prompt")
	}
	if p := coder.prompts[1]; !strings.HasPrefix(p, "archive a,late") || !strings.Contains(p, "Resuming after a provider quota pause") {
		t.Errorf("resume prompt = %q", p)
	}
	if res.prompt != "archive a,late" {
		t.Errorf("result prompt = %q, want the refreshed prompt without the note", res.prompt)
	}
	if pc.Status("claude").Paused {
		t.Error("successful resume did not lift the pause")
	}
}

func TestArchiveCoderLoopStopsAfterRecheck(t *testing.T) {
	cases := map[string]struct {
		plan    ArchiveResumePlan
		err     error
		wantErr error
		wantPR  github.ArchivePR
	}{
		"open archive PR": {plan: ArchiveResumePlan{OpenPR: testArchivePR("https://github.com/o/r/pull/60", 2)}, wantPR: testArchivePR("https://github.com/o/r/pull/60", 2)},
		"ineligible":      {err: fmt.Errorf("%w: reopened", errMilestoneIneligible), wantErr: errMilestoneIneligible},
		"nothing left":    {wantErr: ErrArchiveNotNeeded},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
			gate := newProviderGate(pc, nil, false, "claude", discardLogger())
			dir := t.TempDir()
			partial := filepath.Join(dir, "partial.md")
			coder := &scriptedCoder{step: func(_ int, _, _ string) (*runner.CoderResult, error) {
				if err := os.WriteFile(partial, []byte("retained edit"), 0o600); err != nil {
					t.Fatal(err)
				}
				return nil, quotaErr(time.Now().Add(10 * time.Millisecond))
			}}
			loop := archiveLoop(gate, coder, dir, func(context.Context) (ArchiveResumePlan, error) { return tc.plan, tc.err })
			loop.collect = func(context.Context, string) (git.ImplementationSnapshot, error) {
				t.Fatal("snapshot collected after milestone revalidation stopped the retry")
				return git.ImplementationSnapshot{}, nil
			}
			res, err := loop.run(context.Background(), []string{"a"})
			if tc.wantErr == nil && err != nil || tc.wantErr != nil && !errors.Is(err, tc.wantErr) || res.openPR != tc.wantPR {
				t.Fatalf("run = %+v, %v; want PR %+v, err %v", res, err, tc.wantPR, tc.wantErr)
			}
			if coder.calls() != 1 {
				t.Errorf("coder calls = %d, want 1", coder.calls())
			}
			if got := testcmd.Read(partial); got != "retained edit" {
				t.Errorf("partial archive edit = %q", got)
			}
		})
	}
}

func TestArchiveCoderLoopOnceAndShutdown(t *testing.T) {
	recheck := func(context.Context) (ArchiveResumePlan, error) {
		t.Error("milestone rechecked without a resume")
		return ArchiveResumePlan{}, nil
	}
	quota := func(int, string, string) (*runner.CoderResult, error) {
		return nil, quotaErr(time.Now().Add(time.Hour))
	}

	t.Run("once", func(t *testing.T) {
		gate := newProviderGate(nil, nil, true, "claude", discardLogger())
		coder := &scriptedCoder{step: quota}
		_, err := archiveLoop(gate, coder, t.TempDir(), recheck).run(context.Background(), []string{"a"})
		if _, ok := runner.AsQuotaError(err); !ok {
			t.Fatalf("err = %v, want the quota error", err)
		}
		if coder.calls() != 1 || len(gate.ExhaustedProviders()) != 1 {
			t.Errorf("coder calls = %d, exhausted = %v", coder.calls(), gate.ExhaustedProviders())
		}
	})

	t.Run("shutdown", func(t *testing.T) {
		pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
		gate := newProviderGate(pc, nil, false, "claude", discardLogger())
		coder := &scriptedCoder{step: quota}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := archiveLoop(gate, coder, t.TempDir(), recheck).run(ctx, []string{"a"})
			done <- err
		}()
		waitFor(t, "pause", func() bool { return pc.Status("claude").Paused })
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("err = %v, want context.Canceled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("archive wait did not end on shutdown")
		}
		if coder.calls() != 1 {
			t.Errorf("coder calls = %d, want 1", coder.calls())
		}
	})
}

func TestArchiveHarnessShutdownKeepsObservedOutcome(t *testing.T) {
	for _, tc := range []struct {
		name       string
		once       bool
		err        error
		wantErr    func(error) bool
		status     store.Status
		stepStatus string
	}{
		{"completed timeout", true, context.DeadlineExceeded,
			func(err error) bool { return errors.Is(err, context.DeadlineExceeded) }, store.StatusFailed, stepStatusError},
		{"quota in once mode", true, quotaErr(time.Time{}),
			func(err error) bool { _, ok := runner.AsQuotaError(err); return ok }, store.StatusFailed, stepStatusQuota},
		{"quota in continuous mode", false, quotaErr(time.Time{}),
			func(err error) bool { return errors.Is(err, context.Canceled) }, store.StatusInterrupted, stepStatusQuota},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			env := startTeleEnv(t, 1, nil)
			gate := newProviderGate(nil, nil, tc.once, "claude", discardLogger())
			coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) {
				cancel()
				return nil, tc.err
			}}
			recheck := func(context.Context) (ArchiveResumePlan, error) {
				t.Error("milestone rechecked after shutdown")
				return ArchiveResumePlan{}, ctx.Err()
			}
			tr := env.tele.BeginArchive(completeMilestone(), []string{"lifecycle-auto"})
			_, err := archiveLoop(gate, coder, t.TempDir(), recheck).run(tr.Context(ctx), []string{"lifecycle-auto"})
			tr.Finish("", err)
			if !tc.wantErr(err) {
				t.Errorf("archive loop error = %v", err)
			}
			if coder.calls() != 1 {
				t.Errorf("coder calls = %d, want 1", coder.calls())
			}
			runs := env.runs()
			if len(runs) != 1 {
				t.Fatalf("recorded %d archive runs, want 1", len(runs))
			}
			run := runs[0]
			if run.Status != tc.status || len(run.Steps) != 1 || run.Steps[0].Status != tc.stepStatus {
				t.Errorf("status = %s, steps = %v, want %s and step %s", run.Status, run.Steps, tc.status, tc.stepStatus)
			}
		})
	}
}

func TestWaitArchiveMergeExternalHeadAloneCannotMerge(t *testing.T) {
	requireProcessTier(t)
	pr := testArchivePR(testPRURL, 2)
	dir := t.TempDir()
	testcmd.Install(t, filepath.Join(dir, "gh"), "archive-merged")
	calls := filepath.Join(dir, "calls")
	t.Setenv("PATH", dir)
	t.Setenv("ARCHIVE_CALLS", calls)
	t.Setenv("ARCHIVE_SNAPSHOT", renderResponse("archive-merged.json", map[string]any{
		"Number": pr.Number,
		"URL":    pr.URL,
		"Branch": pr.Branch,
		"Head":   pr.HeadSHA,
	}))

	d := New(Options{Config: &config.Config{Repo: "o/r"}, Owner: "o", Repo: "r", Poll: time.Minute, Logger: discardLogger()})
	state := d.registry.acquire(pr.URL)
	state.externalHead, state.externalHeadBranch = publishedSHA(1), pr.Branch
	d.registry.release(pr.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if got := d.WaitArchiveMerge(ctx, pr); got != PRClosed {
		t.Fatalf("archive wait = %v, want %v", got, PRClosed)
	}
	raw, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(raw); got != "pr view\n" {
		t.Errorf("GitHub calls = %q, want one read and no writes", got)
	}
	state = d.registry.acquire(pr.URL)
	defer d.registry.release(pr.URL)
	if state.expectedHead != "" || state.externalHead != publishedSHA(1) || state.externalHeadBranch != pr.Branch || state.externalHeadReported {
		t.Errorf("registry state = %+v, want only the external head held, unpromoted and unreported", state)
	}
}
