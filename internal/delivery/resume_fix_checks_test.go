package delivery

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

type resumeFixChecks struct {
	*ckEnv
	log     string
	program string
	first   string
}

func newResumeFixChecks(t *testing.T, mode string) *resumeFixChecks {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not available")
	}
	k := newCkEnv(t, fixRow, 2)
	useResumePushTransport(t, k.f)
	dir := t.TempDir()
	r := &resumeFixChecks{ckEnv: k, log: filepath.Join(dir, "checks")}
	t.Setenv("REAL_GIT", realGit)
	t.Setenv("SETUP_LOG", r.log)
	t.Setenv("FIXTURE_EVENTS", filepath.Join(dir, "events"))
	r.program = testcmd.Install(t, filepath.Join(dir, "check-test"), "check-command", "test", mode)
	cfg := k.f.step.Config
	cfg.Repository = &config.RepositoryConfig{Checks: []config.Check{{Name: "test", Run: []string{r.program, "--all"}}}}
	cfg.Coder.Binary = testcmd.Install(t, filepath.Join(dir, "coder"), "check-coder")
	w := &issueWorker{cfg: cfg, repoRoot: k.f.clone, wm: k.f.wm, logger: discardLogger()}
	k.f.step.newChecks = w.resumeStep(discardLogger()).newChecks
	if k.f.step.newChecks == nil {
		t.Fatal("the resume step has no host checks")
	}
	k.f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		commitFix(t, dir, "fix.txt")
		r.first = gitFixture(t, dir, "rev-parse", "HEAD")
		return fixSuccess()
	})
	return r
}

func (r *resumeFixChecks) runs() []string {
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(setupLog(r.t, r.log)), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func (r *resumeFixChecks) wantSaved(res ResumeStepResult) store.ReviewRecord {
	r.t.Helper()
	rec := r.record()
	want := &store.ReviewFixChecks{SHA: res.FixSHA, Checks: []store.ReviewCheck{{Name: "test", Run: []string{r.program, "--all"}}}}
	if rec.Phase != store.ReviewPhasePush || rec.FixSHA != res.FixSHA || !reflect.DeepEqual(rec.FixChecks, want) {
		r.t.Fatalf("record = phase %s fix %s checks %+v, want the checked fix %s with %+v", rec.Phase, rec.FixSHA, rec.FixChecks, res.FixSHA, want)
	}
	if res.CheckedSHA != res.FixSHA || gitFixture(r.t, r.f.clone, "rev-parse", rec.PreservedFixRef) != res.FixSHA {
		r.t.Fatalf("checked %s, preserved ref %s, want both at the fix %s", res.CheckedSHA, rec.PreservedFixRef, res.FixSHA)
	}
	return rec
}

func TestResumedFixSavesTheCheckedSHA(t *testing.T) {
	r := newResumeFixChecks(t, "pass")
	res := r.f.run(context.Background())
	wantOutcome(t, res, ResumeStepDone, "")
	if res.FixSHA != r.first {
		t.Fatalf("fix = %s, want the coder commit %s", res.FixSHA, r.first)
	}
	r.wantSaved(res)
	if got, want := r.runs(), []string{"check test " + r.first}; !reflect.DeepEqual(got, want) {
		t.Fatalf("runs = %q, want %q", got, want)
	}
	r.f.assertNothingPublished()
	r.f.assertGone(r.f.wtPath())
}

func TestResumedFixRepairsAFailedCheck(t *testing.T) {
	r := newResumeFixChecks(t, "fail-once")
	res := r.f.run(context.Background())
	wantOutcome(t, res, ResumeStepDone, "")
	if res.FixSHA == r.first || !strings.EqualFold(gitFixture(t, r.f.clone, "rev-parse", res.FixSHA+"^"), r.first) {
		t.Fatalf("fix = %s, want one repair commit on top of %s", res.FixSHA, r.first)
	}
	r.wantSaved(res)
	want := []string{"check test " + r.first, "agent repair 1", "check test " + res.FixSHA}
	if got := r.runs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("runs = %q, want %q", got, want)
	}
	if got := gitFixture(t, r.f.clone, "rev-parse", "refs/heads/"+rsBranch); got != res.FixSHA {
		t.Fatalf("local branch = %s, want the checked fix %s", got, res.FixSHA)
	}
	r.f.assertNothingPublished()
}

func TestResumedFixWithSpentCheckRepairs(t *testing.T) {
	r := newResumeFixChecks(t, "fail")
	before := r.record()
	res := r.f.run(context.Background())
	wantOutcome(t, res, ResumeStepFailed, ResumeStepChecks)
	if !errors.Is(res.Err, errChecksFailed) || !strings.Contains(res.Err.Error(), "after 2 check repairs") {
		t.Fatalf("err = %v, want the spent check repairs", res.Err)
	}
	runs := r.runs()
	if len(runs) != 5 || runs[0] != "check test "+r.first || runs[1] != "agent repair 1" || runs[3] != "agent repair 2" {
		t.Fatalf("runs = %q, want three checks around two repairs", runs)
	}
	rec := r.record()
	if rec.Phase != store.ReviewPhaseFix || rec.FixSHA != "" || rec.PreservedFixRef != "" || rec.FixChecks != nil ||
		!reflect.DeepEqual(rec.Effects, before.Effects) {
		t.Fatalf("record = %+v, want the unchanged fix phase", rec)
	}
	last := strings.Fields(runs[4])[2]
	if got := gitFixture(t, r.f.clone, "rev-parse", "refs/heads/"+rsBranch); got != last || last == r.first {
		t.Fatalf("local branch = %s, want the last repaired commit %s", got, last)
	}
	r.f.assertNothingPublished()
}

func TestResumedFixWithoutDeclaredChecksSavesNoResult(t *testing.T) {
	k := newCkEnv(t, fixRow, 2)
	if (&issueWorker{cfg: k.f.step.Config}).resumeStep(discardLogger()).newChecks != nil {
		t.Fatal("a configuration without checks wires host checks")
	}
	commitFixOnce(t, k.f)
	res := k.f.run(context.Background())
	wantOutcome(t, res, ResumeStepDone, "")
	rec := k.record()
	if res.CheckedSHA != "" || res.Checks != nil || rec.FixChecks != nil || rec.PreservedFixRef == "" {
		t.Fatalf("result checked %q %v, record %+v, want a preserved fix without a check result", res.CheckedSHA, res.Checks, rec)
	}
	if strings.Contains(string(recordBytes(t, k.e)), "fix_checks") {
		t.Fatal("the record names a check result")
	}
	if d := k.decideAgain(); d.Action != ResumeActionPushFix || d.FixSHA != res.FixSHA {
		t.Fatalf("decision for a record without the check result = %+v", d)
	}
}

type alteredCheckResult struct {
	*ResumeRecordCheckpoint
	alter func(*ResumeStepResult)
}

func (c alteredCheckResult) StepDone(ctx context.Context, d ResumeDecision, r ResumeStepResult) error {
	c.alter(&r)
	return c.ResumeRecordCheckpoint.StepDone(ctx, d, r)
}

func TestResumeCheckpointRefusesAMismatchedCheckResult(t *testing.T) {
	for name, alter := range map[string]func(*ResumeStepResult){
		"another SHA": func(r *ResumeStepResult) {
			r.CheckedSHA, r.Checks = r.HeadSHA, []config.Check{{Name: "test", Run: []string{"npm", "test"}}}
		},
		"no checks": func(r *ResumeStepResult) { r.CheckedSHA = r.FixSHA },
	} {
		t.Run(name, func(t *testing.T) {
			k := newCkEnv(t, fixRow, 2)
			commitFixOnce(t, k.f)
			before := k.record()
			k.f.in.Checkpoint = alteredCheckResult{ResumeRecordCheckpoint: k.cp, alter: alter}
			res := k.f.run(context.Background())
			wantOutcome(t, res, ResumeStepFailed, ResumeStepCheckpoint)
			if !errors.Is(res.Err, ErrResumeRecordChanged) {
				t.Fatalf("err = %v, want a refused check result", res.Err)
			}
			if rec := k.record(); rec.Phase != store.ReviewPhaseFix || rec.FixChecks != nil || len(rec.Effects) != len(before.Effects) {
				t.Fatalf("record = %+v, want no saved fix", rec)
			}
		})
	}
}

func TestResumedACPFixRepairsAFailedCheck(t *testing.T) {
	r := newResumeFixChecks(t, "fail-once")
	bin := t.TempDir()
	cfg := r.f.step.Config
	cfg.Coder = config.AgentConfig{Provider: "agy", Binary: testcmd.Install(t, filepath.Join(bin, "agy"), "retained-coder")}
	resumeACPWorker(t, r.ckEnv, r.f.wm)
	if r.f.step.newChecks == nil || r.f.step.openIssueCoder == nil {
		t.Fatal("the ACP resume step has no host checks or retained coder")
	}
	res := r.f.run(context.Background())
	wantOutcome(t, res, ResumeStepDone, "")
	r.wantSaved(res)
	runs := r.runs()
	if len(runs) != 2 || runs[1] != "check test "+res.FixSHA || runs[0] == runs[1] {
		t.Fatalf("runs = %q, want a failed check and a pass on the repaired fix %s", runs, res.FixSHA)
	}
	first := strings.Fields(runs[0])[2]
	if !strings.EqualFold(gitFixture(t, r.f.clone, "rev-parse", res.FixSHA+"^"), first) {
		t.Fatalf("fix %s does not extend the checked commit %s", res.FixSHA, first)
	}
	turns := strings.Fields(testcmd.Read(filepath.Join(bin, "turns")))
	closed := testcmd.Exists(filepath.Join(bin, "closed"))
	if len(turns) != 2 || turns[0] == turns[1] || !closed {
		t.Fatalf("turns = %v, closed %t, want a fix and a repair in a closed session", turns, closed)
	}
	r.f.assertNothingPublished()
}
