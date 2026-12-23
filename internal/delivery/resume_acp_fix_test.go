package delivery

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func resumeACPWorker(t *testing.T, k *ckEnv, wm *git.WorktreeManager) *issueWorker {
	t.Helper()
	w := &issueWorker{cfg: k.e.cfg, repoRoot: k.f.clone, wm: wm, coderACP: acp.NativeCommand,
		gate: newProviderGate(nil, nil, true, "agy", discardLogger())}
	k.f.step = w.resumeStep(discardLogger())
	return w
}

func TestResumeInterruptedACPFix(t *testing.T) {
	for _, mode := range []string{"clean", "dirty", "manual hold", "uncertain push"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			k := newCkEnv(t, verdictRow, 2)
			useResumePushTransport(t, k.f)
			bin := t.TempDir()
			peer := "quota"
			if mode == "dirty" {
				peer = "dirty quota"
			}
			cfg := k.e.cfg
			cfg.Coder = config.AgentConfig{Provider: "agy", Binary: testcmd.Install(t, filepath.Join(bin, "agy"), "retained-coder", peer)}
			worker := resumeACPWorker(t, k, k.f.wm)
			res := k.f.run(ctx)
			wantOutcome(t, res, ResumeStepPaused, ResumeStepQuota)
			started := k.record()
			if started.Phase != store.ReviewPhaseFix || started.Round != 1 || started.MaxRounds != 3 ||
				len(started.Effects) != 1 || started.Effects[0].State != store.ReviewEffectConfirmed ||
				len(worker.gate.ExhaustedProviders()) != 1 {
				t.Fatalf("paused fix record %+v, providers %v", started, worker.gate.ExhaustedProviders())
			}
			prompt := testcmd.Read(filepath.Join(bin, "interrupted"))
			if !strings.Contains(prompt, "review round 1/2") || !strings.Contains(prompt, started.Verdict.Findings[0].Comment) {
				t.Fatal("fix assignment missing its round or findings")
			}
			reopenLegacyRecords(t, k.e)
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			restarted, err := git.NewWorktreeManager(k.f.clone, "o", "r")
			if err != nil {
				t.Fatal(err)
			}
			resumeACPWorker(t, k, restarted)
			wantTurns := 1
			switch mode {
			case "manual hold":
				k.e.gh.set(func(g *authGH) { g.labels = append(g.labels, needsHumanReviewLabel) })
				_, err := k.tryDecide()
				wantAuthRefusal(t, err, ResumeRefusedHandoff)
			case "dirty":
				if res.Retained == nil || testcmd.Read(filepath.Join(res.Retained.Path, "partial.txt")) != "unfinished" {
					t.Fatalf("lost interrupted edits: %+v", res)
				}
				k.authorize()
				res = k.f.run(ctx)
				wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckout)
			default:
				k.authorize()
				if k.az.Decision.Round != 1 || k.az.Decision.MaxRounds != 2 || k.az.Decision.RecordedMax != 3 {
					t.Fatalf("changed restart budget: %+v", k.az.Decision)
				}
				res = k.f.run(ctx)
				wantOutcome(t, res, ResumeStepDone, "")
				wantTurns = 2
				rec := k.record()
				wantKept(t, started, rec)
				wantEffects(t, "completed fix", rec, started.Effects[0], pushEffect(1, k.f.head, res.FixSHA, store.ReviewEffectAbsent))
				if got := gitFixture(t, k.f.clone, "rev-parse", rec.PreservedFixRef); got != res.FixSHA {
					t.Fatalf("preserved commit %s, expected %s", got, res.FixSHA)
				}
				if mode == "uncertain push" {
					rec.Effects[1].State = store.ReviewEffectPending
					if _, err := k.e.recs.Save(rec); err != nil {
						t.Fatal(err)
					}
					reopenLegacyRecords(t, k.e)
					_, err := k.tryDecide()
					wantAuthRefusal(t, err, ResumeRefusedUnsettled)
				} else if d := k.decideAgain(); d.Action != ResumeActionPushFix || d.FixSHA != res.FixSHA {
					t.Fatalf("wrong step after completed commit: %+v", d)
				}
			}
			turns := strings.Fields(testcmd.Read(filepath.Join(bin, "turns")))
			if len(turns) != wantTurns || wantTurns == 2 && turns[0] == turns[1] ||
				strings.Count(testcmd.Read(filepath.Join(bin, "starts")), "start\n") != wantTurns {
				t.Fatalf("unexpected fresh turns: %v", turns)
			}
			k.f.assertNothingPublished()
		})
	}
}

func TestResumeACPFixAfterLostCommitCheckpoint(t *testing.T) {
	ctx := context.Background()
	k := newCkEnv(t, fixRow, 2)
	useResumePushTransport(t, k.f)
	bin := t.TempDir()
	k.e.cfg.Coder = config.AgentConfig{Provider: "agy", Binary: testcmd.Install(t, filepath.Join(bin, "agy"), "retained-coder")}
	resumeACPWorker(t, k, k.f.wm)
	failure := errors.New("checkpoint write failed")
	r := &flakyRecords{ResumeRecordStore: k.e.recs, saveErr: func(int) error { return failure }}
	var err error
	k.f.in.Checkpoint, err = NewResumeRecordCheckpoint(r, k.az, k.e.auth.Revalidate)
	if err != nil {
		t.Fatal(err)
	}
	first := k.f.run(ctx)
	wantOutcome(t, first, ResumeStepFailed, ResumeStepCheckpoint)
	if !errors.Is(first.Err, failure) || gitFixture(t, k.f.clone, "rev-parse", first.PreservedRef) != first.FixSHA {
		t.Fatalf("lost local commit: %+v", first)
	}
	reopenLegacyRecords(t, k.e)
	k.authorize()
	next := k.f.run(ctx)
	wantOutcome(t, next, ResumeStepRefused, ResumeStepCheckout)
	if !errors.Is(next.Err, git.ErrBranchDiverged) || k.record().Phase != store.ReviewPhaseFix ||
		len(strings.Fields(testcmd.Read(filepath.Join(bin, "turns")))) != 1 {
		t.Fatalf("retried a completed local fix: %+v", next)
	}
	k.f.assertNothingPublished()
}
