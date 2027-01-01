package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/testcmd"
)

type readyRepairFixture struct {
	*resumeStepFixture
	worker   readyRepairWorker
	pending  *PendingReadyPR
	snapshot github.PRSnapshot
	path     string
}

func newReadyRepairFixture(t *testing.T) *readyRepairFixture {
	t.Helper()
	f := newResumeStepFixture(t)
	useResumePushTransport(t, f)
	w := newPublishedRepair(f.step.Config, "o", "r", f.clone, t.TempDir(), 2, f.wm, discardLogger(), nil, nil)
	w.issue = func(context.Context, int) (*github.Issue, error) { return f.in.Issue, nil }
	s := snap("MERGEABLE", "OPEN", f.head)
	s.Number, s.URL, s.HeadRefName = 116, rsPR, rsBranch
	o := newReadyPRObserver(publishedPR{repo: "o/r", url: rsPR, branch: rsBranch}, &prRepairState{expectedHead: f.head}, 0, github.NewClient(nil))
	k := &readyRepairFixture{resumeStepFixture: f, pending: &PendingReadyPR{issue: 97, observer: o}, snapshot: s, path: filepath.Join(t.TempDir(), "ci.json")}
	o.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) { return k.snapshot, nil }
	k.worker = readyRepairWorker{publishedRepair: w, worktrees: f.wm,
		claim: func(_ context.Context, repo string, number int, head string) (github.PRIssueClaim, error) {
			return github.PRIssueClaim{Repo: repo, PRNumber: number, PRURL: rsPR, HeadRef: rsBranch, HeadSHA: head, IssueNumber: 97}, nil
		},
		listedClaim: func(_ context.Context, repo string, number int) (github.PRIssueClaim, error) {
			return github.PRIssueClaim{Repo: repo, PRNumber: number, PRURL: rsPR, HeadRef: rsBranch, HeadSHA: k.remoteHead(), IssueNumber: 97}, nil
		},
		authorize: func(_ context.Context, issue github.Issue) error {
			if issue.Number != 97 {
				t.Fatalf("authorization for issue #%d", issue.Number)
			}
			return nil
		},
		ciPath: func(string, int) (string, error) { return k.path, nil },
	}
	return k
}

func (f *readyRepairFixture) repair(req readypr.Repair) readypr.Outcome {
	f.t.Helper()
	f.pending.repair = f.worker.run
	outcome := f.pending.Repair(context.Background(), 2, req)
	f.assertGone(f.wm.NamedWorktreePath("repair-pr-116"))
	return outcome
}

func TestReadyRepairQuarantinesRetainedCheckout(t *testing.T) {
	f := newReadyRepairFixture(t)
	dir := f.wm.NamedWorktreePath("repair-pr-116")
	f.snapshot.Mergeable = "CONFLICTING"
	f.pending.observer.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		s := f.snapshot
		if testcmd.Exists(dir) {
			writeFixture(t, dir, "unpublished.txt", "keep for recovery")
			s.Mergeable = "MERGEABLE"
		}
		return s, nil
	}
	var quarantines []error
	ctx := readypr.WithHandoff(context.Background(), &readypr.Handoff{Quarantine: func(err error) {
		quarantines = append(quarantines, err)
	}})
	f.pending.repair = f.worker.run
	got := f.pending.Repair(ctx, 2, readypr.Repair{Head: f.head, Conflict: true})
	if got != readypr.Escalated || len(quarantines) != 1 || !errors.Is(quarantines[0], git.ErrWorktreeRetained) {
		t.Fatalf("outcome %s, quarantine calls %v", got, quarantines)
	}
	if got := testcmd.Read(filepath.Join(dir, "unpublished.txt")); got != "keep for recovery" {
		t.Fatalf("retained file = %q", got)
	}
}

func TestReadyRepairRevalidatesInsideCheckout(t *testing.T) {
	f := newReadyRepairFixture(t)
	request := readypr.Repair{Head: f.head, Conflict: true}
	f.snapshot.Mergeable = "CONFLICTING"
	o := f.pending.observer
	for _, tc := range []struct {
		name   string
		change func(*github.PRSnapshot)
		want   readypr.Outcome
	}{
		{"resolved", func(s *github.PRSnapshot) { s.Mergeable = "MERGEABLE" }, ""},
		{"held", func(s *github.PRSnapshot) { s.Labels = []string{needsHumanReviewLabel} }, ""},
		{"base", func(s *github.PRSnapshot) { s.BaseRefName = "release" }, ""},
		{"closed", func(s *github.PRSnapshot) { s.State = "CLOSED" }, readypr.Closed},
		{"merged", func(s *github.PRSnapshot) { s.State = "MERGED" }, readypr.Merged},
		{"external head", func(s *github.PRSnapshot) { s.HeadSHA = publishedSHA(2) }, readypr.Escalated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			o.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
				reads++
				s := f.snapshot
				if reads == 2 {
					if !testcmd.Exists(f.wm.NamedWorktreePath("repair-pr-116")) {
						t.Fatal("missing fresh checkout")
					}
					tc.change(&s)
				}
				return s, nil
			}
			if got := f.repair(request); got != tc.want || reads < 2 || o.state.repairs != 0 {
				t.Fatalf("outcome %s reads %d state %+v", got, reads, o.state)
			}
			f.assertNothingPublished()
		})
	}
}

func TestReadyRepairRechecksApprovalClaimAndFetchedHead(t *testing.T) {
	f := newReadyRepairFixture(t)
	request := readypr.Repair{Head: f.head, Failed: &github.FailedRunAttempt{RunID: 7, Attempt: 2}}
	approved := f.worker.authorize
	f.worker.authorize = func(context.Context, github.Issue) error { return errors.New("approval revoked") }
	if got := f.repair(request); got != "" {
		t.Fatal(got)
	}
	f.worker.authorize = approved
	verify := f.worker.claim
	f.worker.claim = func(context.Context, string, int, string) (github.PRIssueClaim, error) {
		return github.PRIssueClaim{}, github.ErrUnverifiedClaim
	}
	if got := f.repair(request); got != readypr.Escalated {
		t.Fatal(got)
	}
	f.worker.claim = verify
	external := f.pushOther("external", "external")
	if got := f.repair(request); got != readypr.Escalated || f.remoteHead() != external || f.pending.observer.state.repairs != 0 {
		t.Fatal(got)
	}
}

func (f *readyRepairFixture) conflict(t *testing.T) {
	t.Helper()
	writeFixture(t, f.clone, fixtureTasks, "- [ ] 1.1 Done\n- [x] 1.2 Open\n")
	gitFixture(t, f.clone, "commit", "-qam", "complete other task")
	gitFixture(t, f.clone, "push", "origin", "main")
	f.snapshot.Mergeable = "CONFLICTING"
}

func recordReadyReportWrites(t *testing.T) string {
	t.Helper()
	requireProcessTier(t)
	bin := t.TempDir()
	testcmd.Install(t, filepath.Join(bin, "gh"), "conflict-report-gh")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	writes := filepath.Join(bin, "writes")
	t.Setenv("FACTORY_REPORT_WRITES", writes)
	return writes
}

func TestReadyConflictAtLimitEscalatesBeforeDraft(t *testing.T) {
	f := newReadyRepairFixture(t)
	f.conflict(t)
	state := f.pending.observer.state
	state.repairs = maxConflictRepairs
	f.worker.draft = func(context.Context, string, string) error {
		t.Fatal("returned exhausted branch to Draft")
		return nil
	}
	writes := recordReadyReportWrites(t)
	if got := f.repair(readypr.Repair{Head: f.head, Conflict: true}); got != readypr.Escalated || state.repairs != maxConflictRepairs || testcmd.Read(writes) != "comment\nlabel\n" {
		t.Fatalf("outcome %s, state %+v", got, state)
	}
	f.assertNothingPublished()
}

func newRepairableReadyConflict(t *testing.T) *readyRepairFixture {
	t.Helper()
	f := newReadyRepairFixture(t)
	f.conflict(t)
	state := f.pending.observer.state
	state.repairs = maxConflictRepairs - 1
	f.worker.draft = func(context.Context, string, string) error { f.snapshot.IsDraft = true; return nil }
	f.pending.observer.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		s := f.snapshot
		s.HeadSHA = f.remoteHead()
		if s.HeadSHA != f.head {
			s.Mergeable = "MERGEABLE"
		}
		return s, nil
	}
	build := f.worker.newRepairer
	f.worker.newRepairer = func(dir, branch, url, subject string, prompt taskPrompts, l *slog.Logger) *conflictRepairer {
		r := build(dir, branch, url, subject, prompt, l)
		r.newCoder = func(int) runner.Coder { return f.coder }
		return r
	}
	f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		if !f.snapshot.IsDraft || state.repairs != maxConflictRepairs || gitFixture(t, dir, "rev-parse", "HEAD") != f.head {
			t.Fatal("coder called before Draft and reservation at the verified head")
		}
		writeFixture(t, dir, fixtureTasks, "- [x] 1.1 Done\n- [x] 1.2 Open\n")
		return fixSuccess()
	})
	return f
}

func TestReadyConflictReviewsRepairedHead(t *testing.T) {
	f := newRepairableReadyConflict(t)
	state := f.pending.observer.state
	var approved string
	newLoop := f.worker.newReviewLoop
	f.worker.newReviewLoop = func(issue *github.Issue, prompt taskPrompts, dir, branch, url string, l *slog.Logger) *reviewLoop {
		loop := newLoop(issue, prompt, dir, branch, url, l)
		loop.newReviewer = func(config.AgentConfig, int) runner.Reviewer {
			return &fakeReviewer{results: []*runner.ReviewResult{approve()}}
		}
		loop.comment = func(_ context.Context, _, _, body string) error {
			head := f.remoteHead()
			if !strings.Contains(body, head) || head == f.head {
				t.Fatalf("review comment on wrong head %s", body)
			}
			approved = head
			return nil
		}
		loop.ready = func(context.Context, string, string) error {
			if approved != f.remoteHead() {
				t.Fatal("promoted before renewed approval")
			}
			f.snapshot.IsDraft = false
			return nil
		}
		return loop
	}
	if got := f.repair(readypr.Repair{Head: f.head, Conflict: true}); got != "" || approved == "" || approved != state.expectedHead || f.snapshot.IsDraft || state.repairs != maxConflictRepairs {
		t.Fatalf("outcome %s, approved %s, state %+v, Draft %v", got, approved, state, f.snapshot.IsDraft)
	}
}

func TestReadyConflictHandsOffAfterReviewExhaustion(t *testing.T) {
	f := newRepairableReadyConflict(t)
	f.step.Config.Reviewer.MaxRounds = 1
	writes := recordReadyReportWrites(t)
	reviewer := &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}
	gh := &fakeGH{}
	newLoop := f.worker.newReviewLoop
	f.worker.newReviewLoop = func(issue *github.Issue, prompt taskPrompts, dir, branch, url string, l *slog.Logger) *reviewLoop {
		loop := newLoop(issue, prompt, dir, branch, url, l)
		loop.newReviewer = func(config.AgentConfig, int) runner.Reviewer { return reviewer }
		loop.comment = gh.comment
		return loop
	}
	if got := f.repair(readypr.Repair{Head: f.head, Conflict: true}); got != readypr.HandedOff {
		t.Fatalf("outcome %s, want handoff", got)
	}
	if len(gh.comments) != 2 || !strings.Contains(gh.comments[0], reviewer.results[0].Summary) || gh.comments[1] != escalationNote(1, 1, roundsExhausted) {
		t.Fatalf("expected the review and one escalation report, got %q", gh.comments)
	}
	if got := testcmd.Read(writes); got != "label\n" {
		t.Fatalf("expected only the escalation label after reporting, got %q", got)
	}
}

func TestReadyCIRerunRevalidatesAttemptAndReservesAcrossSlots(t *testing.T) {
	f := newReadyRepairFixture(t)
	state := f.pending.observer.state
	state.repairs = maxConflictRepairs
	req := readypr.Repair{Head: f.head, Failed: &github.FailedRunAttempt{RunID: 7, Attempt: 2}}
	runs := strings.NewReplacer(publishedSHA(0), f.head, "feat/issue-7-x", rsBranch, `"number": 9`, `"number": 116`).Replace(observedRunsJSON)
	readRuns, posts := 0, 0
	changeAttempt := true
	f.worker.client = github.NewClient(func(_ context.Context, args ...string) (string, error) {
		call := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(call, "api repos/o/r/actions/runs?"):
			readRuns++
			if changeAttempt && readRuns == 2 {
				return strings.Replace(runs, `"run_attempt": 2`, `"run_attempt": 3`, 1), nil
			}
			return runs, nil
		case strings.Contains(call, "/attempts/2/jobs?"):
			return `{"total_count":1,"jobs":[{"id":42,"conclusion":"failure","steps":[]}]}`, nil
		case strings.HasSuffix(call, "/annotations"):
			return "[]", nil
		case strings.HasSuffix(call, "/rerun-failed-jobs"):
			b, err := loadCI(f.path, rsPR)
			if err != nil || b.Attempts != 1 || b.rerunReservation(7, 2) == nil {
				t.Fatalf("rerun without reservation %+v %v", b, err)
			}
			posts++
			return "", nil
		}
		t.Fatalf("unexpected gh %s", call)
		return "", nil
	})
	if got := f.repair(req); got != "" || posts != 0 || testcmd.Exists(f.path) {
		t.Fatal("changed attempt reserved or retried", got)
	}
	changeAttempt = false
	for i := 0; i < 2; i++ {
		if got := f.repair(req); got != "" || posts != 1 || state.repairs != maxConflictRepairs {
			t.Fatalf("outcome %s, reruns %d, state %+v", got, posts, state)
		}
	}
	f.pending.observer.ciStatus = failedRunStatus(func(context.Context, string, github.PRSnapshot) (*github.FailedRunAttempt, error) {
		return req.Failed, nil
	})
	if o := f.pending.Observe(context.Background()); o.Repair.Failed != nil || o.After <= 0 {
		t.Fatalf("immediately reclaimed slot for same attempt: %+v", o)
	}
	if o := f.pending.Observe(context.Background()); o.Repair.Failed == nil {
		t.Fatalf("stopped observing failed attempt: %+v", o)
	}
	f.assertNothingPublished()
}

func TestReadyRepairPreservesTerminalOutcome(t *testing.T) {
	for _, tc := range []struct {
		state string
		want  readypr.Outcome
	}{{"MERGED", readypr.Merged}, {"CLOSED", readypr.Closed}} {
		t.Run(tc.state, func(t *testing.T) {
			f := newRepairableReadyConflict(t)
			f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
				writeFixture(t, dir, fixtureTasks, "- [x] 1.1 Done\n- [x] 1.2 Open\n")
				f.snapshot.State = tc.state
				return fixSuccess()
			})
			got := f.repair(readypr.Repair{Head: f.head, Conflict: true})
			ref := gitFixture(t, f.clone, "for-each-ref", "--format=%(objectname)", "refs/dumb-factory/preserved/")
			if !git.IsFullCommitSHA(ref) || ref == f.head || f.remoteHead() != f.head || got != tc.want {
				t.Fatalf("outcome %s, preserved %q, remote %s", got, ref, f.remoteHead())
			}
		})
	}
}

func TestReadyRepairReportsWorkspaceChange(t *testing.T) {
	for _, tc := range []struct {
		name     string
		labels   []string
		resolved bool
		want     string
	}{
		{"report", nil, false, "comment\nlabel\n"},
		{"held", []string{needsHumanReviewLabel}, false, ""},
		{"resolved", nil, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReadyRepairFixture(t)
			writes := recordReadyReportWrites(t)
			writeFixture(t, filepath.Dir(writes), filepath.Base(writes), "")
			external := f.pushOther("external", "external")
			f.snapshot.Mergeable = "CONFLICTING"
			reads := 0
			f.pending.observer.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
				reads++
				s := f.snapshot
				if reads > 1 {
					s.HeadSHA = external
					s.Labels = tc.labels
					if tc.resolved {
						s.Mergeable = "MERGEABLE"
					}
				}
				return s, nil
			}
			got := f.repair(readypr.Repair{Head: f.head, Conflict: true})
			actual := testcmd.Read(writes)
			if got != readypr.Escalated || actual != tc.want || f.remoteHead() != external {
				t.Fatalf("outcome %s, writes %q", got, actual)
			}
		})
	}
}

func TestReadyRepairReportsDivergedBranch(t *testing.T) {
	for _, rewritten := range []bool{false, true} {
		t.Run(fmt.Sprintf("rewritten=%v", rewritten), func(t *testing.T) {
			f := newReadyRepairFixture(t)
			bin := t.TempDir()
			testcmd.Install(t, filepath.Join(bin, "gh"), "archive-escalation-gh")
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("ARCHIVE_CALLS", filepath.Join(bin, "calls"))
			t.Setenv("ARCHIVE_COMMENTED", filepath.Join(bin, "comment"))
			tree := gitFixture(t, f.clone, "rev-parse", f.head+"^{tree}")
			parent := f.head
			if rewritten {
				parent += "^"
			}
			other := gitFixture(t, f.clone, "commit-tree", tree, "-p", parent, "-m", "other history")
			gitFixture(t, f.clone, "update-ref", "refs/heads/"+rsBranch, other)
			f.snapshot.Mergeable = "CONFLICTING"
			if got := f.repair(readypr.Repair{Head: f.head, Conflict: true}); got != readypr.Escalated {
				t.Fatalf("outcome = %s", got)
			}
			if comment := testcmd.Read(filepath.Join(bin, "comment")); !strings.Contains(comment, string(conflictLocalDiverged)) {
				t.Fatalf("comment = %q", comment)
			}
			if got := gitFixture(t, f.clone, "rev-parse", "refs/heads/"+rsBranch); got != other {
				t.Fatalf("local branch moved to %s", got)
			}
		})
	}
}

func TestReadyRepairEndsDuringCheckout(t *testing.T) {
	for _, tc := range []struct {
		name     string
		conflict bool
		state    string
		want     readypr.Outcome
	}{
		{"conflict merged", true, "MERGED", readypr.Merged},
		{"conflict closed", true, "CLOSED", readypr.Closed},
		{"CI merged", false, "MERGED", readypr.Merged},
		{"CI closed", false, "CLOSED", readypr.Closed},
		{"unverified merge", true, "MERGED", readypr.Escalated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReadyRepairFixture(t)
			writes := recordReadyReportWrites(t)
			external := f.pushOther("external", "external")
			request := readypr.Repair{Head: f.head, Conflict: tc.conflict}
			if tc.conflict {
				f.snapshot.Mergeable = "CONFLICTING"
			} else {
				request.Failed = &github.FailedRunAttempt{RunID: 7, Attempt: 2}
			}
			reads := 0
			f.pending.observer.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
				reads++
				s := f.snapshot
				if reads > 1 {
					s.State = tc.state
					if tc.want == readypr.Escalated {
						s.Number++
					}
					s.HeadSHA = external
				}
				return s, nil
			}
			if got := f.repair(request); got != tc.want || testcmd.Exists(writes) || f.remoteHead() != external {
				t.Fatalf("outcome %s, reads %d, reported %v", got, reads, testcmd.Exists(writes))
			}
		})
	}
}

func newReadyCIFixture(t *testing.T) *readyRepairFixture {
	t.Helper()
	f := newReadyRepairFixture(t)

	runs := strings.NewReplacer(publishedSHA(0), f.head, "feat/issue-7-x", rsBranch, `"number": 9`, `"number": 116`).Replace(observedRunsJSON)
	f.worker.client = github.NewClient(func(_ context.Context, args ...string) (string, error) {
		call := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(call, "api repos/o/r/actions/runs?"):
			return runs, nil
		case strings.Contains(call, "/attempts/2/jobs?"):
			return `{"total_count":1,"jobs":[{"id":42,"conclusion":"failure","steps":[{"name":"test","conclusion":"failure"}]}]}`, nil
		case strings.HasSuffix(call, "--log-failed"):
			return "test failed", nil
		}
		t.Fatalf("unexpected gh %s", call)
		return "", nil
	})
	build := f.worker.newRepairer
	f.worker.newRepairer = func(dir, branch, url, subject string, prompt taskPrompts, l *slog.Logger) *conflictRepairer {
		r := build(dir, branch, url, subject, prompt, l)
		r.newCICoder = func(int) runner.Coder { return f.coder }
		return r
	}
	return f
}

func TestReadyCIEndsDuringRepair(t *testing.T) {
	for _, terminal := range []struct {
		state string
		want  readypr.Outcome
	}{{"MERGED", readypr.Merged}, {"CLOSED", readypr.Closed}} {
		for _, phase := range []string{"commit", "last attempt without commit", "before push", "coder failure", "draft failure"} {
			t.Run(terminal.state+"/"+phase, func(t *testing.T) {
				f := newReadyCIFixture(t)
				writes := recordReadyReportWrites(t)
				attempts := 1
				if phase == "last attempt without commit" {
					attempts = maxCIAttempts
					b := ciBudget{PR: rsPR, Head: f.head, Run: 7, Attempt: 2, Attempts: attempts - 1}
					if err := b.save(f.path); err != nil {
						t.Fatal(err)
					}
				}
				f.worker.reviewEnabled = true
				f.worker.draft = func(context.Context, string, string) error {
					if phase == "draft failure" {
						f.snapshot.State = terminal.state
						return errors.New("draft failed")
					}
					if phase != "before push" {
						t.Fatal("unexpected Draft write")
					}
					f.snapshot.IsDraft = true
					f.snapshot.State = terminal.state
					return nil
				}
				f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
					if phase != "last attempt without commit" {
						commitFix(t, dir, "ci-fix")
					}
					if phase != "before push" && phase != "draft failure" {
						f.snapshot.State = terminal.state
					}
					if phase == "coder failure" {
						return nil, errors.New("coder failed")
					}
					return fixSuccess()
				})
				got := f.repair(readypr.Repair{Head: f.head, Failed: &github.FailedRunAttempt{RunID: 7, Attempt: 2}})
				b, err := loadCI(f.path, rsPR)
				if err != nil || got != terminal.want || b.Handoff != "" || b.Attempts != attempts || testcmd.Exists(writes) {
					t.Fatalf("outcome %s, handoff %q, attempts %d, writes %v, error %v", got, b.Handoff, b.Attempts, testcmd.Exists(writes), err)
				}
				f.assertNothingPublished()
			})
		}
	}
}
