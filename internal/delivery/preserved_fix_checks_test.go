package delivery

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func runDetachedCheck(c testcmd.Command) int {
	name, branch, mode := c.Data[0], c.Data[1], c.Data[2]
	gitPath := os.Getenv("REAL_GIT")
	head, err := exec.Command(gitPath, "rev-parse", "HEAD").Output()
	testcmd.Must(err)
	state := "detached"
	if ref, err := exec.Command(gitPath, "symbolic-ref", "-q", "HEAD").Output(); err == nil {
		state = strings.TrimSpace(string(ref))
	}
	list, err := exec.Command(gitPath, "worktree", "list", "--porcelain").Output()
	testcmd.Must(err)
	holder := "free"
	if strings.Contains(string(list), "branch refs/heads/"+branch+"\n") {
		holder = "held"
	}
	dir, err := os.Getwd()
	testcmd.Must(err)
	testcmd.Append(os.Getenv("SETUP_LOG"), fmt.Sprintf("check %s %s %s %s %s\n", name, strings.TrimSpace(string(head)), state, holder, filepath.Base(dir)))
	if mode == "fail" {
		fmt.Print(checkFailureOutput)
		return 1
	}
	return 0
}

type preservedChecks struct {
	*resumePushFixture
	log, program string
	approvals    int
	revokeAt     int
	pushes       int
}

func newPreservedChecks(t *testing.T, setupMode, checkMode string) *preservedChecks {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not available")
	}
	k := newResumePushFixture(t, fixRow)
	dir := t.TempDir()
	r := &preservedChecks{resumePushFixture: k, log: filepath.Join(dir, "commands")}
	t.Setenv("REAL_GIT", realGit)
	t.Setenv("SETUP_LOG", r.log)
	npm := testcmd.Install(t, filepath.Join(dir, "npm"), "setup-command", "npm", setupMode)
	r.program = testcmd.Install(t, filepath.Join(dir, "check-test"), "detached-check", "test", rsBranch, checkMode)
	k.f.step.Config.Repository = &config.RepositoryConfig{
		SetupCommands: [][]string{{npm, "ci"}},
		Checks:        []config.Check{{Name: "test", Run: []string{r.program, "--all"}}},
	}
	ignoreDependencies(k.f)
	k.f.wm.AcceptIgnoredFiles(true)
	k.f.step.approve = func(_ context.Context, role string) error {
		r.approvals++
		if role != roleFix {
			t.Errorf("approval role = %q, want %q", role, roleFix)
		}
		if r.revokeAt > 0 && r.approvals >= r.revokeAt {
			return errors.New("the approval label was removed")
		}
		return nil
	}
	k.push = k.f.step.preservedFixPush()
	k.push.Logger = discardLogger()
	k.push.Git = func(ctx context.Context, dir string, args ...string) (string, error) {
		out, err := hostcmd.Git(ctx, dir, args...)
		if isFixturePush(args) {
			r.pushes++
			if err == nil {
				r.reportLanded()
			}
		}
		return out, err
	}
	return r
}

func (r *preservedChecks) savedResult() *store.ReviewFixChecks {
	return &store.ReviewFixChecks{SHA: r.result.FixSHA, Checks: []store.ReviewCheck{{Name: "test", Run: []string{r.program, "--all"}}}}
}

func (r *preservedChecks) saveChecks(checks *store.ReviewFixChecks) {
	r.t.Helper()
	rec := r.record()
	rec.FixChecks = checks
	if _, err := r.e.recs.Save(rec); err != nil {
		r.t.Fatal(err)
	}
}

func (r *preservedChecks) restart(head string) {
	r.t.Helper()
	reopenLegacyRecords(r.t, r.e)
	r.a, r.az = resumePushAuthorization(r.t, r.e, handoffPR, head)
}

func (r *preservedChecks) commands() []string {
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(setupLog(r.t, r.log)), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func (r *preservedChecks) detachedRun() string {
	return "check test " + r.result.FixSHA + " detached free resume-pr-116-checks"
}

func (r *preservedChecks) wantPushed(next ResumeAuthorization, err error) {
	r.t.Helper()
	if err != nil || next.Decision.Action != ResumeActionReview || next.Decision.HeadSHA != r.result.FixSHA {
		r.t.Fatalf("push = %+v, %v", next.Decision, err)
	}
	if r.pushes != 1 || r.f.remoteHead() != r.result.FixSHA {
		r.t.Fatalf("pushes = %d, remote = %s, want one push of %s", r.pushes, r.f.remoteHead(), r.result.FixSHA)
	}
	rec := r.record()
	if rec.Effects[len(rec.Effects)-1].State != store.ReviewEffectConfirmed || !reflect.DeepEqual(rec.FixChecks, r.savedResult()) {
		r.t.Fatalf("record = %+v, want the confirmed push with the check result %+v", rec, r.savedResult())
	}
}

func (r *preservedChecks) wantWithheld(before store.ReviewRecord) {
	r.t.Helper()
	if got := r.record(); !reflect.DeepEqual(got, before) {
		r.t.Fatalf("record changed to %+v", got)
	}
	if r.pushes != 0 || r.f.remoteHead() != r.f.head {
		r.t.Fatalf("pushes = %d, remote = %s, want nothing pushed", r.pushes, r.f.remoteHead())
	}
	if got := gitFixture(r.t, r.f.clone, "rev-parse", "refs/heads/"+rsBranch); got != r.result.FixSHA {
		r.t.Fatalf("local branch = %s, want the fix %s", got, r.result.FixSHA)
	}
	r.assertKept()
	r.f.assertGone(r.f.wm.NamedWorktreePath("resume-pr-116-checks"))
}

func TestPreservedFixPushAcceptsTheSavedResultAfterARestart(t *testing.T) {
	r := newPreservedChecks(t, "ignored", "fail")
	r.saveChecks(r.savedResult())
	r.restart(r.f.head)
	next, err := r.push.Run(context.Background(), r.a, r.az)
	r.wantPushed(next, err)
	if got := r.commands(); len(got) != 0 || r.approvals != 0 {
		t.Fatalf("commands = %q, approvals = %d, want no setup and no check", got, r.approvals)
	}
	r.assertKept()
}

func TestPreservedFixPushChecksARecordWithoutAUsableResult(t *testing.T) {
	for name, saved := range map[string]func(r *preservedChecks) []store.ReviewCheck{
		"older record": nil,
		"other checks": func(*preservedChecks) []store.ReviewCheck {
			return []store.ReviewCheck{{Name: "test", Run: []string{"npm", "test"}}}
		},
		"renamed check": func(r *preservedChecks) []store.ReviewCheck {
			return []store.ReviewCheck{{Name: "unit", Run: []string{r.program, "--all"}}}
		},
		"one more check": func(r *preservedChecks) []store.ReviewCheck {
			return []store.ReviewCheck{{Name: "test", Run: []string{r.program, "--all"}}, {Name: "lint", Run: []string{"npm", "run", "lint"}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPreservedChecks(t, "ignored", "pass")
			if saved != nil {
				r.saveChecks(&store.ReviewFixChecks{SHA: r.result.FixSHA, Checks: saved(r)})
			}
			r.restart(r.f.head)
			next, err := r.push.Run(context.Background(), r.a, r.az)
			r.wantPushed(next, err)
			if got, want := r.commands(), []string{"npm ci", r.detachedRun()}; !reflect.DeepEqual(got, want) {
				t.Fatalf("commands = %q, want setup and one check in the detached worktree at the fix: %q", got, want)
			}
			if r.approvals != 2 {
				t.Fatalf("approvals = %d, want one before setup and one before the checks", r.approvals)
			}
			r.f.assertGone(r.f.wm.NamedWorktreePath("resume-pr-116-checks"))
			r.assertKept()
		})
	}
}

func TestPreservedFixPushKeepsTheRecordAndRefAfterAFailure(t *testing.T) {
	for _, tc := range []struct {
		name, setup, check string
		commands           int
		want               error
	}{
		{"failed check", "ignored", "fail", 2, errChecksFailed},
		{"failed setup", "fail", "pass", 1, errSetupFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPreservedChecks(t, tc.setup, tc.check)
			before := r.record()
			_, err := r.push.Run(context.Background(), r.a, r.az)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if got := r.commands(); len(got) != tc.commands {
				t.Fatalf("commands = %q, want %d without a check repair", got, tc.commands)
			}
			r.wantWithheld(before)

			r.restart(r.f.head)
			if _, err := r.push.Run(context.Background(), r.a, r.az); !errors.Is(err, tc.want) {
				t.Fatalf("second resume = %v, want the checks to run again and fail", err)
			}
			r.wantWithheld(before)
		})
	}
}

func TestPreservedFixPushRefusesARevokedApproval(t *testing.T) {
	for _, tc := range []struct {
		name     string
		revokeAt int
		commands []string
		want     error
	}{
		{"before setup", 1, nil, errSetupApproval},
		{"before the checks", 2, []string{"npm ci"}, errCheckApproval},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPreservedChecks(t, "ignored", "pass")
			r.revokeAt = tc.revokeAt
			before := r.record()
			_, err := r.push.Run(context.Background(), r.a, r.az)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if got := r.commands(); !reflect.DeepEqual(got, tc.commands) {
				t.Fatalf("commands = %q, want %q", got, tc.commands)
			}
			r.wantWithheld(before)
		})
	}
}

func TestPreservedFixPushStartsNoChecksAfterTheFirstSignal(t *testing.T) {
	r := newPreservedChecks(t, "ignored", "pass")
	before := r.record()
	control := shutdown.New(context.Background())
	defer control.Force()
	control.Stop()
	_, err := r.push.Run(control.Execution(), r.a, r.az)
	if !shutdown.IsStopped(err) {
		t.Fatalf("err = %v, want a stop by shutdown", err)
	}
	if got := r.commands(); len(got) != 0 || r.approvals != 0 {
		t.Fatalf("commands = %q, approvals = %d, want nothing started", got, r.approvals)
	}
	r.wantWithheld(before)
}

func TestPreservedFixReadbackRunsNoChecks(t *testing.T) {
	t.Run("pushed outside the factory", func(t *testing.T) {
		r := newPreservedChecks(t, "ignored", "fail")
		gitFixture(t, r.f.clone, "push", r.f.remote, r.result.FixSHA+":refs/heads/"+rsBranch)
		r.reportLanded()
		r.restart(r.result.FixSHA)
		next, err := r.push.Run(context.Background(), r.a, r.az)
		if err != nil || next.Decision.Action != ResumeActionReview || next.Decision.HeadSHA != r.result.FixSHA {
			t.Fatalf("readback = %+v, %v", next.Decision, err)
		}
		if got := r.commands(); len(got) != 0 || r.pushes != 0 || r.approvals != 0 {
			t.Fatalf("commands = %q, pushes = %d, approvals = %d, want a readback alone", got, r.pushes, r.approvals)
		}
		if rec := r.record(); rec.FixChecks != nil || rec.Effects[len(rec.Effects)-1].State != store.ReviewEffectConfirmed {
			t.Fatalf("record = %+v, want the confirmed push without a check result", rec)
		}
	})
	t.Run("dispatched with an uncertain outcome", func(t *testing.T) {
		r := newPreservedChecks(t, "ignored", "pass")
		r.push.Git = func(ctx context.Context, dir string, args ...string) (string, error) {
			out, err := hostcmd.Git(ctx, dir, args...)
			if isFixturePush(args) {
				r.pushes++
				if err != nil {
					t.Fatalf("real push: %v", err)
				}
				return "", errors.New("fixture lost the response")
			}
			return out, err
		}
		_, err := r.push.Run(context.Background(), r.a, r.az)
		if !errors.Is(err, ErrResumeFixPushUnconfirmed) || r.pushes != 1 {
			t.Fatalf("uncertain push = %v, pushes = %d", err, r.pushes)
		}
		rec := r.record()
		if rec.Effects[len(rec.Effects)-1].State != store.ReviewEffectPending || !reflect.DeepEqual(rec.FixChecks, r.savedResult()) {
			t.Fatalf("record = %+v, want the pending push with the saved check result", rec)
		}
		checked := r.commands()
		if want := []string{"npm ci", r.detachedRun()}; !reflect.DeepEqual(checked, want) {
			t.Fatalf("commands = %q, want %q", checked, want)
		}

		r.reportLanded()
		r.restart(r.result.FixSHA)
		next, err := r.push.Run(context.Background(), r.a, r.az)
		if err != nil || next.Decision.Action != ResumeActionReview || next.Decision.HeadSHA != r.result.FixSHA {
			t.Fatalf("readback = %+v, %v", next.Decision, err)
		}
		if got := r.commands(); !reflect.DeepEqual(got, checked) || r.pushes != 1 || r.approvals != 2 {
			t.Fatalf("commands = %q, pushes = %d, approvals = %d, want no new check and no new push", got, r.pushes, r.approvals)
		}
		if rec := r.record(); rec.Effects[len(rec.Effects)-1].State != store.ReviewEffectConfirmed {
			t.Fatalf("record = %+v, want the confirmed push", rec)
		}
		r.assertKept()
	})
}

func TestResumeStepWiresThePreservedFixPush(t *testing.T) {
	cfg := &config.Config{Repo: "o/r"}
	var roles []string
	step := &ResumeStep{Config: cfg, approve: func(_ context.Context, role string) error {
		roles = append(roles, role)
		return nil
	}}
	p := step.preservedFixPush()
	if p.Config != cfg || p.approve == nil {
		t.Fatalf("push = %+v, want the step configuration and approval", p)
	}
	if err := p.approve(context.Background()); err != nil || !reflect.DeepEqual(roles, []string{roleFix}) {
		t.Fatalf("approval = %v, roles = %q", err, roles)
	}
	if (&ResumeStep{}).preservedFixPush().approve != nil {
		t.Fatal("a step without an approval gate wires an approval")
	}
}
