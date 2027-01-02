package delivery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"dumb-factory/internal/git"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

const resumeFixtureURL = "git@github.com:o/r.git"

func ignoreHook(t *testing.T, hook string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if err := os.Remove(hook + ".exe"); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := os.Chmod(hook, 0o600); err != nil {
		t.Fatal(err)
	}
}

func useResumePushTransport(t *testing.T, f *resumeStepFixture) {
	t.Helper()
	useLocalGitTransport(t, f.remote)
	gitFixture(t, f.clone, "remote", "set-url", "origin", resumeFixtureURL)
	t.Cleanup(func() { gitFixture(t, f.clone, "remote", "set-url", "origin", f.remote) })
}

func useLocalGitTransport(t *testing.T, remote string) {
	t.Helper()
	ssh := testcmd.Install(t, filepath.Join(t.TempDir(), "local-ssh"), "ssh")
	t.Setenv("GIT_SSH_COMMAND", "")
	if err := os.Unsetenv("GIT_SSH_COMMAND"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_SSH", ssh)
	t.Setenv("GIT_SSH_VARIANT", "simple")
	t.Setenv("DF_RESUME_LOCAL_RECEIVER", remote)
}

func resumePushAuthorization(t *testing.T, e *authEnv, pr int, head string) (*ResumeEvidenceAuthorizer, ResumeAuthorization) {
	t.Helper()
	a, err := NewResumeEvidenceAuthorizer(e.cfg, e.gh.client(), e.recs, ResumeTarget{Repo: "o/r", PR: pr, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	az, err := a.Authorize(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return a, az
}

func confirmFixtureResumePush(t *testing.T, f *resumeStepFixture, a *ResumeEvidenceAuthorizer, az ResumeAuthorization) ResumeAuthorization {
	t.Helper()
	useResumePushTransport(t, f)
	p := ResumeFixPush{Worktrees: f.wm}
	next, err := p.Run(context.Background(), a, az)
	if err != nil {
		t.Fatal(err)
	}
	gitFixture(t, f.clone, "remote", "set-url", "origin", f.remote)
	return next
}

func (k *ckEnv) confirmFixturePush() {
	k.t.Helper()
	a, az := resumePushAuthorization(k.t, k.e, handoffPR, k.f.head)
	confirmFixtureResumePush(k.t, k.f, a, az)
}

type resumePushFixture struct {
	*ckEnv
	result ResumeStepResult
	push   ResumeFixPush
	a      *ResumeEvidenceAuthorizer
	az     ResumeAuthorization
}

func newResumePushFixture(t *testing.T, row func(*testing.T, string) ResumeInput) *resumePushFixture {
	t.Helper()
	k := newCkEnv(t, row, 2)
	k.f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		commitFix(t, dir, "fix-one.txt")
		commitFix(t, dir, "fix-two.txt")
		return fixSuccess()
	})
	res := k.f.run(context.Background())
	wantOutcome(t, res, ResumeStepDone, "")
	useResumePushTransport(t, k.f)
	a, az := resumePushAuthorization(t, k.e, handoffPR, k.f.head)
	if az.Decision.Action != ResumeActionPushFix || az.Record.PreservedFixRef != res.PreservedRef {
		t.Fatalf("push authorization = %+v", az)
	}
	return &resumePushFixture{k, res, ResumeFixPush{Worktrees: k.f.wm}, a, az}
}

func isFixturePush(args []string) bool {
	return slices.Contains(args, "push") && slices.ContainsFunc(args, func(arg string) bool {
		return strings.HasPrefix(arg, "remote.dumb-factory-pre-push-") && strings.HasSuffix(arg, ".url="+resumeFixtureURL)
	})
}

func (k *resumePushFixture) reportLanded() {
	k.e.gh.set(func(g *authGH) { g.head = k.result.FixSHA })
}

func (k *resumePushFixture) resumeLanded(ctx context.Context, a *ResumeEvidenceAuthorizer) {
	k.t.Helper()
	control := shutdown.New(ctx)
	defer control.Force()
	k.f.step.Git = func(ctx context.Context, dir string, args ...string) (string, error) {
		if isFixturePush(args) {
			k.t.Fatal("resume tried to push the landed fix again")
		}
		if slices.Contains(args, "ls-remote") {
			control.Stop()
		}
		return hostcmd.Git(ctx, dir, args...)
	}
	result, err := runResume(control.Execution(), a, k.f.step)
	if !shutdown.IsStopped(err) || result.Action != ResumeActionReview || result.Target.Head != k.result.FixSHA {
		k.t.Fatalf("restart = %+v, %v", result, err)
	}
	rec := k.record()
	if rec.Effects[len(rec.Effects)-1].State != store.ReviewEffectConfirmed {
		k.t.Fatalf("landed push was not confirmed: %+v", rec)
	}
}

func (k *resumePushFixture) beginPushTrace() (*runTrace, func(bool)) {
	k.t.Helper()
	base := gitFixture(k.t, k.f.clone, "rev-parse", "origin/main")
	env := startTeleEnv(k.t, 1, nil)
	tr := env.tele.begin(store.BlueprintIssue, store.RunSummary{
		Kind: store.KindResume, Slot: 1, IssueNumber: k.az.Issue.Number, PRURL: k.az.PRURL, Branch: rsBranch,
	})
	return tr, func(recorded bool) {
		k.t.Helper()
		var want []store.ChangeSize
		if recorded {
			want = []store.ChangeSize{{TestData: &store.LineCounts{}, BaseSHA: base, HeadSHA: k.result.FixSHA,
				Documentation: store.LineCounts{Added: 1, Deleted: 1}, Other: store.LineCounts{Added: 3}}}
		}
		if sizes := runForIssue(k.t, env.runs(), k.az.Issue.Number).ChangeSizes; !reflect.DeepEqual(sizes, want) {
			k.t.Errorf("preserved fix sizes = %+v, want %+v", sizes, want)
		}
	}
}

func (k *resumePushFixture) assertKept() {
	k.t.Helper()
	if got := gitFixture(k.t, k.f.clone, "rev-parse", k.result.PreservedRef); got != k.result.FixSHA {
		k.t.Errorf("preserved ref = %s, want %s", got, k.result.FixSHA)
	}
	if k.f.coder.calls() != 1 || k.f.reviewer.calls != 0 {
		k.t.Errorf("Developer calls = %d, reviewer calls = %d", k.f.coder.calls(), k.f.reviewer.calls)
	}
}

func TestRunResumeRestartsAtPushFixWithBusyBranch(t *testing.T) {
	k := newResumePushFixture(t, fixRow)
	inUse := filepath.Join(t.TempDir(), "in-use")
	gitFixture(t, k.f.clone, "worktree", "add", inUse, rsBranch)
	reopenLegacyRecords(t, k.e)
	a, _ := resumePushAuthorization(t, k.e, handoffPR, k.f.head)
	before := k.record()

	result, err := runResume(context.Background(), a, k.f.step)
	if !errors.Is(err, git.ErrBranchBusy) || result.Action != ResumeActionPushFix || result.LastStep.Outcome != "" {
		t.Fatalf("direct PushFix result = %+v, %v", result, err)
	}
	if got := k.record(); !reflect.DeepEqual(got, before) {
		t.Fatalf("pre-dispatch refusal changed the record to %+v", got)
	}
	if got := k.f.remoteHead(); got != k.f.head {
		t.Errorf("remote moved to %s, want %s", got, k.f.head)
	}
	k.assertKept()
}

func TestResumePushPublishesOnePreservedFix(t *testing.T) {
	held := inputAt(store.ReviewPhaseVerdict, store.ReviewVerdictRequestChanges, fixFailed)
	for name, row := range map[string]func(*testing.T, string) ResumeInput{"unheld": fixRow, "technical": held, "legacy": legacy116Row} {
		name, row := name, row
		t.Run(name, func(t *testing.T) {
			k := newResumePushFixture(t, row)
			tr, checkSize := k.beginPushTrace()
			ctx := withTrace(context.Background(), tr)
			gitFixture(t, k.f.clone, "tag", "-a", "fixture-tag", "-m", "tag", k.result.FixSHA)
			gitFixture(t, k.f.clone, "config", "push.followTags", "true")
			gitFixture(t, k.f.clone, "config", "remote.origin.mirror", "true")
			gitFixture(t, k.f.clone, "branch", "keep-local", k.result.FixSHA)
			tracking := gitFixture(t, k.f.clone, "rev-parse", "refs/remotes/origin/"+rsBranch)
			calls := 0
			k.push.Git = func(ctx context.Context, dir string, args ...string) (string, error) {
				out, err := hostcmd.Git(ctx, dir, args...)
				if isFixturePush(args) {
					calls++
					if err != nil {
						t.Errorf("real push: %v", err)
					}
					k.reportLanded()
				}
				return out, err
			}
			next, err := k.push.Run(ctx, k.a, k.az)
			if err != nil || next.Decision.Action != ResumeActionReview || next.Decision.Round != 2 ||
				next.Decision.HeadSHA != k.result.FixSHA || !sameResumeHandoff(k.az.Decision.Handoff, next.Decision.Handoff) ||
				next.Record.Effects[len(next.Record.Effects)-1].State != store.ReviewEffectConfirmed {
				t.Fatalf("next review = %+v, %v", next, err)
			}
			if _, err := k.push.Run(ctx, k.a, k.az); err == nil {
				t.Fatal("duplicate request for the old head succeeded")
			}
			a, _ := resumePushAuthorization(t, k.e, handoffPR, k.result.FixSHA)
			k.resumeLanded(ctx, a)
			if got := gitFixture(t, k.f.remote, "for-each-ref", "--format=%(refname)"); got != "refs/heads/"+rsBranch+"\nrefs/heads/main" {
				t.Errorf("remote refs = %q", got)
			}
			if got := gitFixture(t, k.f.clone, "rev-parse", "refs/remotes/origin/"+rsBranch); got != tracking {
				t.Errorf("origin tracking ref moved from %s to %s", tracking, got)
			}
			if calls != 1 || k.f.remoteHead() != k.result.FixSHA {
				t.Fatalf("push calls = %d, remote = %s", calls, k.f.remoteHead())
			}
			k.assertKept()
			tr.finishIssue(ResultMerged)
			checkSize(true)
		})
	}
}

func TestResumeOmitsSizeForPreservedFixPushedOutsideFactory(t *testing.T) {
	k := newResumePushFixture(t, fixRow)
	gitFixture(t, k.f.clone, "push", k.f.remote, k.result.FixSHA+":refs/heads/"+rsBranch)
	k.reportLanded()
	a, _ := resumePushAuthorization(t, k.e, handoffPR, k.result.FixSHA)
	tr, checkSize := k.beginPushTrace()
	k.resumeLanded(withTrace(context.Background(), tr), a)
	tr.finishIssue(ResultMerged)
	checkSize(false)
}

func TestResumePushReconcilesUncertainDispatch(t *testing.T) {
	requireFullSuite(t)
	for _, name := range []string{"failed before send", "lost reply", "lost reply with GitHub lag", "canceled after send", "GitHub lag", "post-push hold", "confirm save failed"} {
		t.Run(name, func(t *testing.T) {
			k := newResumePushFixture(t, fixRow)
			tr, checkSize := k.beginPushTrace()
			ctx, cancel := context.WithCancel(withTrace(context.Background(), tr))
			defer cancel()
			flaky := &resumePushTestStore{ReviewRecords: k.e.recs}
			k.a.records = flaky
			if name == "confirm save failed" {
				flaky.onSave = func(rec store.ReviewRecord) error {
					if rec.Effects[len(rec.Effects)-1].State == store.ReviewEffectConfirmed {
						return errors.New("confirmation save failed")
					}
					return nil
				}
			}
			calls := 0
			k.push.Git = func(ctx context.Context, dir string, args ...string) (string, error) {
				if !isFixturePush(args) {
					return hostcmd.Git(ctx, dir, args...)
				}
				calls++
				if name == "failed before send" {
					return "", errors.New("fixture could not send")
				}
				out, err := hostcmd.Git(ctx, dir, args...)
				if err != nil {
					t.Fatalf("real push: %v", err)
				}
				if name != "GitHub lag" && name != "lost reply with GitHub lag" {
					k.reportLanded()
				}
				switch name {
				case "canceled after send":
					cancel()
				case "post-push hold":
					k.e.gh.set(func(g *authGH) { g.labels = append(g.labels, needsHumanReviewLabel) })
				case "lost reply", "lost reply with GitHub lag":
					return "", errors.New("fixture lost the response")
				}
				return out, nil
			}
			next, err := k.push.Run(ctx, k.a, k.az)
			if name == "lost reply" {
				if err != nil || next.Decision.Action != ResumeActionReview {
					t.Fatalf("lost response reconciliation = %+v, %v", next, err)
				}
			} else {
				if !errors.Is(err, ErrResumeFixPushUnconfirmed) || next.Decision.Action != "" {
					t.Fatalf("uncertain push = %+v, %v", next, err)
				}
				rec := k.record()
				if rec.Effects[len(rec.Effects)-1].State != store.ReviewEffectPending {
					t.Fatalf("unconfirmed result changed the pending effect: %+v", rec)
				}
				rec.Effects[len(rec.Effects)-1].State = store.ReviewEffectAbsent
				if _, err := k.e.recs.Save(rec); !errors.Is(err, store.ErrReviewRecordInvalid) {
					t.Fatalf("the store allowed the dispatched fix to become absent: %v", err)
				}
			}
			tr.finishIssue(ResultCanceled)
			checkSize(name != "failed before send" && name != "canceled after send" && name != "lost reply with GitHub lag")
			if _, err := k.push.Run(context.Background(), k.a, k.az); err == nil {
				t.Fatal("duplicate stale request succeeded")
			}
			reopenLegacyRecords(t, k.e)
			if name != "failed before send" {
				k.reportLanded()
				if name == "post-push hold" {
					k.e.gh.set(func(g *authGH) { g.labels = []string{"agent:claude"} })
				}
				a, landed := resumePushAuthorization(t, k.e, handoffPR, k.result.FixSHA)
				if name != "lost reply" {
					if _, err := a.RecordCheckpoint(landed); !errors.Is(err, ErrResumeRecordUnsupported) {
						t.Fatalf("unconfirmed push admitted the reviewer: %v", err)
					}
				}
				retry, checkRetrySize := k.beginPushTrace()
				k.resumeLanded(withTrace(context.Background(), retry), a)
				retry.finishIssue(ResultMerged)
				checkRetrySize(name != "lost reply")
			} else {
				a, err := NewResumeEvidenceAuthorizer(k.e.cfg, k.e.gh.client(), k.e.recs, k.a.target)
				if err != nil {
					t.Fatal(err)
				}
				_, err = a.Authorize(context.Background())
				wantAuthRefusal(t, err, ResumeRefusedUnsettled)
				if k.f.remoteHead() != k.f.head {
					t.Fatal("the failed push moved the remote")
				}
			}
			if calls != 1 {
				t.Errorf("push calls = %d, want one", calls)
			}
			k.assertKept()
		})
	}
}

type resumePushTestStore struct {
	*store.ReviewRecords
	onSave  func(store.ReviewRecord) error
	onGuard func(store.ReviewRecord)
}

func (s *resumePushTestStore) Save(rec store.ReviewRecord) (store.ReviewRecord, error) {
	if s.onSave != nil {
		if err := s.onSave(rec); err != nil {
			return store.ReviewRecord{}, err
		}
	}
	return s.ReviewRecords.Save(rec)
}

func (s *resumePushTestStore) DispatchPreservedFix(ctx context.Context, want store.ReviewRecord, revalidate func() error, dispatch func()) (store.ReviewRecord, error) {
	if s.onGuard != nil {
		s.onGuard(want)
	}
	return s.ReviewRecords.DispatchPreservedFix(ctx, want, revalidate, dispatch)
}

func TestResumePushStopsAtChangedAbsentCheckpoint(t *testing.T) {
	for _, name := range []string{"canceled", "revised"} {
		t.Run(name, func(t *testing.T) {
			k := newResumePushFixture(t, fixRow)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			k.a.records = &resumePushTestStore{ReviewRecords: k.e.recs, onGuard: func(want store.ReviewRecord) {
				rec := k.record()
				if !reflect.DeepEqual(rec, want) || rec.Effects[len(rec.Effects)-1].State != store.ReviewEffectAbsent {
					t.Fatalf("dispatch guard entered without the exact absent intent: %+v", rec)
				}
				if name == "canceled" {
					cancel()
				} else if _, err := k.e.recs.Save(rec); err != nil {
					t.Fatal(err)
				}
			}}
			k.push.Git = func(ctx context.Context, dir string, args ...string) (string, error) {
				if isFixturePush(args) {
					t.Fatal("Git dispatched after the absent checkpoint changed")
				}
				return hostcmd.Git(ctx, dir, args...)
			}
			_, err := k.push.Run(ctx, k.a, k.az)
			want := store.ErrReviewRecordStale
			if name == "canceled" {
				want = context.Canceled
			}
			rec := k.record()
			if !errors.Is(err, want) || k.f.remoteHead() != k.f.head || rec.Effects[len(rec.Effects)-1].State != store.ReviewEffectAbsent {
				t.Fatalf("changed checkpoint error = %v, remote = %s", err, k.f.remoteHead())
			}
			k.assertKept()
		})
	}
}

func TestRecordedHandoffPushCanRestartAfterFinalReadFails(t *testing.T) {
	for _, name := range []string{"transient read error", "canceled read"} {
		t.Run(name, func(t *testing.T) {
			k := newResumePushFixture(t, inputAt(store.ReviewPhaseVerdict, store.ReviewVerdictRequestChanges, fixFailed))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			wantErr := errors.New("temporary failure reading the promotion timeline")
			if name == "canceled read" {
				wantErr = context.Canceled
			}
			reads := 0
			k.a.records = &resumePushTestStore{ReviewRecords: k.e.recs, onGuard: func(store.ReviewRecord) {
				k.e.gh.fail = func(kind string, _ int) error {
					if kind != "promotion-closing" {
						return nil
					}
					reads++
					if name == "canceled read" {
						cancel()
					}
					return wantErr
				}
			}}
			sends := 0
			k.push.Git = func(ctx context.Context, dir string, args ...string) (string, error) {
				out, err := hostcmd.Git(ctx, dir, args...)
				if isFixturePush(args) {
					sends++
					if err == nil {
						k.reportLanded()
					}
				}
				return out, err
			}
			before := k.record()
			_, err := k.push.Run(ctx, k.a, k.az)
			if !errors.Is(err, wantErr) || reads != 1 || sends != 0 || !reflect.DeepEqual(k.record(), before) ||
				k.f.remoteHead() != before.HeadSHA {
				t.Fatalf("failed preflight = %v, reads = %d, sends = %d, record = %+v", err, reads, sends, k.record())
			}

			k.e.gh.fail = nil
			reopenLegacyRecords(t, k.e)
			a, az := resumePushAuthorization(t, k.e, handoffPR, before.HeadSHA)
			next, err := k.push.Run(context.Background(), a, az)
			if err != nil || sends != 1 || next.Decision.Action != ResumeActionReview ||
				k.f.remoteHead() != k.result.FixSHA || next.Record.Effects[3].State != store.ReviewEffectConfirmed {
				t.Fatalf("restart = %+v, %v, sends = %d", next.Decision, err, sends)
			}
			if _, err := k.push.Run(context.Background(), a, az); err == nil || sends != 1 {
				t.Fatalf("stale dispatch = %v, sends = %d", err, sends)
			}
		})
	}
}

func TestResumePushRefusesChangedEvidenceBeforeDispatch(t *testing.T) {
	requireFullSuite(t)
	for _, name := range []string{"foreign fetch URL", "foreign push URL", "multiple push URLs", "wrong ref", "symbolic ref",
		"diverged branch", "checked out branch", "non-fast-forward", "ignored hook", "unsupported hooks", "disabled hook", "new hold", "claim changed",
		"branch changed", "mergeability unknown", "changed revision", "canceled"} {
		t.Run(name, func(t *testing.T) {
			k := newResumePushFixture(t, fixRow)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := k.record()
			switch name {
			case "foreign fetch URL":
				gitFixture(t, k.f.clone, "remote", "set-url", "origin", "git@github.com:elsewhere/repo.git")
			case "foreign push URL":
				gitFixture(t, k.f.clone, "remote", "set-url", "--push", "origin", "git@github.com:elsewhere/repo.git")
			case "multiple push URLs":
				gitFixture(t, k.f.clone, "config", "--add", "remote.origin.pushurl", resumeFixtureURL)
				gitFixture(t, k.f.clone, "config", "--add", "remote.origin.pushurl", "https://github.com/o/r.git")
			case "disabled hook":
				gitFixture(t, k.f.clone, "config", "hook.pre-push.enabled", "false")
			case "wrong ref":
				gitFixture(t, k.f.clone, "update-ref", k.result.PreservedRef, k.f.head)
			case "symbolic ref":
				gitFixture(t, k.f.clone, "symbolic-ref", k.result.PreservedRef, "refs/heads/"+rsBranch)
			case "diverged branch":
				gitFixture(t, k.f.clone, "update-ref", "refs/heads/"+rsBranch, gitFixture(t, k.f.clone, "rev-parse", "main"))
			case "checked out branch":
				path := filepath.Join(t.TempDir(), "other")
				gitFixture(t, k.f.clone, "worktree", "add", path, rsBranch)
				writeFixture(t, path, "retain.txt", "keep this work")
				t.Cleanup(func() {
					if data, err := os.ReadFile(filepath.Join(path, "retain.txt")); err != nil || string(data) != "keep this work" {
						t.Errorf("local work lost: %q, %v", data, err)
					}
				})
			case "non-fast-forward":
				k.az.Record.HeadSHA = k.result.FixSHA
				k.az.Record.FixSHA = k.f.head
				k.az.Record.PreservedFixRef = preservedRefPrefix + "resume-fix-" + k.f.head
				k.az.Record.Effects[1] = pushEffect(1, k.result.FixSHA, k.f.head, store.ReviewEffectAbsent)
				k.az.Decision = ResumeDecision{Action: ResumeActionPushFix, Round: 1, HeadSHA: k.result.FixSHA, FixSHA: k.f.head}
				k.a.target.Head = k.result.FixSHA
				gitFixture(t, k.f.clone, "update-ref", k.az.Record.PreservedFixRef, k.f.head)
				gitFixture(t, k.f.clone, "update-ref", "refs/heads/"+rsBranch, k.f.head)
			}
			dispatched := false
			k.push.Git = func(ctx context.Context, dir string, args ...string) (string, error) {
				if isFixturePush(args) {
					dispatched = true
					return "", errors.New("unexpected dispatch")
				}
				if slices.Contains(args, "--probe") {
					if name == "unsupported hooks" {
						return "", nil
					}
					if name == "ignored hook" {
						for _, arg := range args {
							if hooks, ok := strings.CutPrefix(arg, "core.hooksPath="); ok {
								ignoreHook(t, filepath.Join(hooks, "pre-push"))
							}
						}
					}
					k.e.gh.set(func(g *authGH) {
						switch name {
						case "new hold":
							g.labels = append(g.labels, needsHumanReviewLabel)
						case "claim changed":
							g.contenders = []int{56}
						case "branch changed":
							g.branch = "feat/issue-97-other"
						case "mergeability unknown":
							g.mergeable = "UNKNOWN"
						}
					})
					if name == "changed revision" {
						var err error
						want, err = k.e.recs.Save(want)
						if err != nil {
							t.Fatal(err)
						}
					}
					if name == "canceled" {
						cancel()
					}
				}
				return hostcmd.Git(ctx, dir, args...)
			}
			next, err := k.push.Run(ctx, k.a, k.az)
			if err == nil || dispatched || next.Decision.Action != "" {
				t.Fatalf("unsafe dispatch: next = %+v, error = %v, dispatched = %v", next, err, dispatched)
			}
			if !reflect.DeepEqual(k.record(), want) || k.f.remoteHead() != k.f.head || k.f.coder.calls() != 1 {
				t.Fatal("refusal changed the record, remote or Developer count")
			}
		})
	}
}

func TestResumePushRefusesLateDestinationChange(t *testing.T) {
	k := newResumePushFixture(t, fixRow)
	calls := 0
	k.push.Git = func(ctx context.Context, dir string, args ...string) (string, error) {
		if !isFixturePush(args) {
			return hostcmd.Git(ctx, dir, args...)
		}
		calls++
		remote := args[len(args)-2]
		changed := slices.Clone(args)
		at := slices.Index(changed, "remote."+remote+".pushurl="+resumeFixtureURL)
		if at < 0 {
			t.Fatal("missing explicit push URL")
		}
		changed[at] = "remote." + remote + ".pushurl=git@github.com:elsewhere/repo.git"
		out, err := hostcmd.Git(ctx, dir, changed...)
		if err == nil {
			t.Error("real Git accepted the substituted push destination")
		}
		return out, err
	}
	_, err := k.push.Run(context.Background(), k.a, k.az)
	if !errors.Is(err, ErrResumeFixPushUnconfirmed) || calls != 1 || k.f.remoteHead() != k.f.head {
		t.Fatalf("push calls = %d, remote = %s, error = %v", calls, k.f.remoteHead(), err)
	}
	k.assertKept()
}

func TestResumePushRequiresGitReadbackAfterRestart(t *testing.T) {
	k := newResumePushFixture(t, fixRow)
	k.reportLanded()
	a, az := resumePushAuthorization(t, k.e, handoffPR, k.result.FixSHA)
	before := k.record()
	next, err := k.push.Run(context.Background(), a, az)
	if !errors.Is(err, ErrResumeFixPushUnconfirmed) || next.Decision.Action != "" || !reflect.DeepEqual(k.record(), before) {
		t.Fatalf("inconsistent readback = %+v, %v", next, err)
	}
	k.assertKept()
}

func TestResumePushGuardsAdvertisedOldSHA(t *testing.T) {
	for _, name := range []string{"branch advanced before advertisement", "branch advanced during receive"} {
		t.Run(name, func(t *testing.T) {
			k := newResumePushFixture(t, fixRow)
			middle := gitFixture(t, k.f.clone, "rev-parse", k.result.FixSHA+"^")
			gitFixture(t, k.f.remote, "fetch", "-q", k.f.clone, middle)
			if name == "branch advanced during receive" {
				hook := filepath.Join(k.f.remote, "hooks", "pre-receive")
				testcmd.Install(t, hook, "advance", middle, k.f.head)
			}
			calls := 0
			k.push.Git = func(ctx context.Context, dir string, args ...string) (string, error) {
				if isFixturePush(args) {
					calls++
					if name == "branch advanced before advertisement" {
						gitFixture(t, k.f.remote, "update-ref", "refs/heads/"+rsBranch, middle, k.f.head)
					}
					out, err := hostcmd.Git(ctx, dir, args...)
					if err == nil {
						t.Error("real Git accepted a push over a changed old SHA")
					}
					return out, err
				}
				return hostcmd.Git(ctx, dir, args...)
			}
			_, err := k.push.Run(context.Background(), k.a, k.az)
			if !errors.Is(err, ErrResumeFixPushUnconfirmed) || calls != 1 || k.f.remoteHead() != middle {
				t.Fatalf("push calls = %d, remote = %s, error = %v", calls, k.f.remoteHead(), err)
			}
			k.assertKept()
		})
	}
}

func TestResumePushConcurrentDuplicateDispatchesOnce(t *testing.T) {
	k := newResumePushFixture(t, fixRow)
	a2, az2 := resumePushAuthorization(t, k.e, handoffPR, k.f.head)
	var calls atomic.Int32
	k.push.Git = func(ctx context.Context, dir string, args ...string) (string, error) {
		pushing := isFixturePush(args)
		if pushing {
			calls.Add(1)
		}
		out, err := hostcmd.Git(ctx, dir, args...)
		if pushing && err == nil {
			k.reportLanded()
		}
		return out, err
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, err := k.push.Run(context.Background(), k.a, k.az)
		errs <- err
	}()
	go func() {
		defer wg.Done()
		_, err := k.push.Run(context.Background(), a2, az2)
		errs <- err
	}()
	wg.Wait()
	successes := 0
	for i := 0; i < 2; i++ {
		if <-errs == nil {
			successes++
		}
	}
	if calls.Load() != 1 || successes != 1 || k.f.remoteHead() != k.result.FixSHA {
		t.Fatalf("pushes = %d, successes = %d, remote = %s", calls.Load(), successes, k.f.remoteHead())
	}
	k.assertKept()
}
