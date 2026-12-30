package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

const reviewCheckWorkflow = "REVIEW FIX WORKFLOW"

type reviewCheckEnv struct {
	*checkEnv
	loop      *recordedLoop
	world     *commentWorld
	session   *issueCoderSession
	branch    string
	published string
	pushed    []string
	ctx       context.Context
}

func newReviewCheckEnv(t *testing.T, transport string, checks func(*checkEnv) []config.Check) *reviewCheckEnv {
	t.Helper()
	c := newCheckEnv(t, transport)
	c.checks(checks(c)...)
	c.cfg.Reviewer = &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "codex"}, MaxRounds: 2}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	e := &reviewCheckEnv{checkEnv: c, branch: c.cell.branch(), ctx: ctx}
	if c.acp {
		gitFixture(t, c.dir, "checkout", "--detach", "-q")
		e.session = c.w.openIssueCoder(ctx, matrixIssue, c.dir)
		t.Cleanup(func() { _ = e.session.close() })
		if _, err := e.session.run(ctx, stepImplement, matrixIssue, c.dir, "", "", "implement", nil); err != nil {
			t.Fatal(err)
		}
		e.branch = e.session.branch
	}
	e.published = gitFixture(t, c.dir, "rev-parse", "HEAD")
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
	l, world := newMarkedLoopOn(t, 2, rev, successCoder(), &fakeGH{initialHead: e.published})
	e.loop, e.world = l, world
	production := c.w.newReviewLoop(l.issue, testTask(reviewCheckWorkflow), c.dir, e.branch, l.prURL, c.w.logger)
	if production.newChecks == nil {
		t.Fatal("the review loop has no host checks")
	}
	l.newChecks, l.workflowPrompt, l.logger = production.newChecks, reviewCheckWorkflow, c.w.logger
	l.session, l.workDir, l.branch, l.checkpoint.branch = e.session, c.dir, e.branch, e.branch
	l.newCoder = func(round int) runner.Coder {
		if c.acp {
			t.Fatal("launched a headless fix coder beside the retained coder")
		}
		return c.w.newReviewFixCoder(fmt.Sprintf("issue-%d-review-fix-%d", matrixIssue, round), c.w.logger)
	}
	l.checkoutHead = func(ctx context.Context, repo, dir, branch string) (string, error) {
		co, err := git.VerifyCheckout(ctx, dir, repo, branch)
		return co.HeadSHA, err
	}
	l.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
		snap, err := world.gh.snapshot(ctx, repo, url)
		snap.HeadRefName = l.branch
		return snap, err
	}
	push := l.push
	l.push = func(ctx context.Context, repo, dir, branch, head string, logger *slog.Logger) (string, error) {
		e.pushed = append(e.pushed, head)
		return push(ctx, repo, dir, branch, head, logger)
	}
	return e
}

func (e *reviewCheckEnv) run() reviewOutcome {
	e.t.Helper()
	return e.loop.run(context.WithValue(e.ctx, launchIssueKey{}, *e.loop.issue))
}

func (e *reviewCheckEnv) branchHead() string {
	e.t.Helper()
	return gitFixture(e.t, e.dir, "rev-parse", "refs/heads/"+e.branch)
}

func (e *reviewCheckEnv) checkedHeads() []string {
	var heads []string
	for _, run := range e.checkRuns() {
		if head := strings.Fields(run)[1]; !slices.Contains(heads, head) {
			heads = append(heads, head)
		}
	}
	return heads
}

func (e *reviewCheckEnv) fixTurns() int {
	if e.acp {
		return e.turns() - 1
	}
	return e.turns()
}

func (e *reviewCheckEnv) requirePushed(head string) {
	e.t.Helper()
	if !slices.Equal(e.pushed, []string{head}) || e.world.gh.remoteHead != head {
		e.t.Fatalf("pushes = %q, remote head %s; want one push of the checked head %s\n%s", e.pushed, e.world.gh.remoteHead, head, logText(e.logs))
	}
	if got := e.branchHead(); got != head {
		e.t.Fatalf("local branch = %s, want the pushed head %s", got, head)
	}
	if head == e.published {
		e.t.Fatalf("pushed the reviewed head %s", head)
	}
}

func TestChecksPassBeforeReviewFixPush(t *testing.T) {
	for _, transport := range transports() {
		t.Run(transport, func(t *testing.T) {
			e := newReviewCheckEnv(t, transport, func(c *checkEnv) []config.Check {
				return []config.Check{c.check("lint", "pass"), c.check("test", "pass")}
			})
			if got := e.run(); got != reviewApproved {
				t.Fatalf("outcome = %v, want approved\n%s", got, logText(e.logs))
			}
			fix := e.branchHead()
			e.requireRuns([]string{fix}, "lint", "test")
			e.requirePushed(fix)
			if e.fixTurns() != 1 {
				t.Fatalf("fix turns = %d, want only the review fix", e.fixTurns())
			}
			if !e.acp {
				if got, want := e.order(), "agent fix\ncheck lint "+fix+"\ncheck test "+fix+"\n"; got != want {
					t.Fatalf("order = %q, want %q", got, want)
				}
			}
			e.requireLog("host checks passed on the review fix", "checked_sha="+fix)
		})
	}
}

func TestCheckRepairBeforeReviewFixPush(t *testing.T) {
	for _, transport := range transports() {
		t.Run(transport, func(t *testing.T) {
			e := newReviewCheckEnv(t, transport, func(c *checkEnv) []config.Check {
				return []config.Check{c.check("lint", "pass"), c.check("test", "fail-once")}
			})
			if got := e.run(); got != reviewApproved {
				t.Fatalf("outcome = %v, want approved\n%s", got, logText(e.logs))
			}
			heads := e.checkedHeads()
			if len(heads) != 2 || heads[0] == e.published {
				t.Fatalf("checked heads = %q, want the fix and its check repair", heads)
			}
			fix, repaired := heads[0], heads[1]
			e.requireRuns([]string{fix, repaired}, "lint", "test")
			e.requirePushed(repaired)
			if e.fixTurns() != 2 {
				t.Fatalf("fix turns = %d, want the review fix and one check repair", e.fixTurns())
			}
			if got := gitFixture(t, e.dir, "rev-parse", repaired+"^"); got != fix {
				t.Fatalf("parent of the repaired head = %s, want the fix %s", got, fix)
			}
			e.requireLog("check failed", "running coder to repair a failed check", "check repair committed", "new_head="+repaired, "check_repairs=1")
			if !e.acp {
				if got, want := e.order(), "agent fix\ncheck lint "+fix+"\ncheck test "+fix+"\nagent repair 1\ncheck lint "+repaired+"\ncheck test "+repaired+"\n"; got != want {
					t.Fatalf("order = %q, want %q", got, want)
				}
				prompt := e.read(filepath.Join(e.bin, "repair-1.prompt"))
				for _, want := range []string{reviewCheckWorkflow, "## Check repair 1/2", "Before publication or push", "check `test`", "on existing branch " + e.branch + " at " + fix + ", and it failed:"} {
					if !strings.Contains(prompt, want) {
						t.Fatalf("repair prompt lacks %q:\n%s", want, prompt)
					}
				}
			}
		})
	}
}

func TestSpentCheckRepairsWithholdReviewFixPush(t *testing.T) {
	for _, transport := range transports() {
		t.Run(transport, func(t *testing.T) {
			e := newReviewCheckEnv(t, transport, func(c *checkEnv) []config.Check {
				return []config.Check{c.check("test", "fail")}
			})
			if got := e.run(); got != reviewEscalated || e.loop.escalation != checksFailed {
				t.Fatalf("outcome = %v, reason %q; want an escalation for failed checks\n%s", got, e.loop.escalation, logText(e.logs))
			}
			heads := e.checkedHeads()
			if len(heads) != 3 || len(e.checkRuns()) != 3 {
				t.Fatalf("check runs = %q, want one run before and after each of two repairs", e.checkRuns())
			}
			if e.fixTurns() != 3 {
				t.Fatalf("fix turns = %d, want the review fix and two check repairs", e.fixTurns())
			}
			if len(e.pushed) != 0 || e.world.gh.publishedHead() != e.published {
				t.Fatalf("pushes = %q, remote head %s; want nothing pushed", e.pushed, e.world.gh.publishedHead())
			}
			if got := e.branchHead(); got != heads[2] {
				t.Fatalf("local branch = %s, want the commits kept at %s", got, heads[2])
			}
			for i, head := range heads[1:] {
				if got := gitFixture(t, e.dir, "rev-parse", head+"^"); got != heads[i] {
					t.Fatalf("parent of %s = %s, want %s", head, got, heads[i])
				}
			}
			if !slices.Equal(e.world.gh.labels, []string{automationStoppedLabel}) {
				t.Fatalf("labels = %q, want %s", e.world.gh.labels, automationStoppedLabel)
			}
			comments := e.world.gh.comments
			if len(comments) != 2 || !strings.Contains(comments[1], string(checksFailed)) {
				t.Fatalf("comments = %q, want the review and an escalation for failed checks", comments)
			}
			e.requireLog("withholding the review fix push: host checks did not pass; the commits stay on the local branch",
				`check \"test\" still fails on `+heads[2]+` after 2 check repairs`)
		})
	}
}

func TestReviewFixPushNamesTheCheckedHead(t *testing.T) {
	e := newReviewCheckEnv(t, "subprocess", func(c *checkEnv) []config.Check {
		return []config.Check{c.check("test", "commit")}
	})
	if got := e.run(); got != reviewEscalated || e.loop.escalation != headChanged {
		t.Fatalf("outcome = %v, reason %q; want the moved head refused\n%s", got, e.loop.escalation, logText(e.logs))
	}
	runs := e.checkRuns()
	if len(runs) != 1 {
		t.Fatalf("check runs = %q, want one", runs)
	}
	checked := strings.Fields(runs[0])[1]
	if checked == e.branchHead() {
		t.Fatalf("the check did not move the head from %s", checked)
	}
	if len(e.pushed) != 0 || e.world.gh.publishedHead() != e.published {
		t.Fatalf("pushes = %q, remote head %s; want nothing pushed", e.pushed, e.world.gh.publishedHead())
	}
	e.requireLog("refusing to push a review fix that differs from the checked head", "checked_sha="+checked, "head_sha="+e.branchHead())
}

func TestReviewLoopWithoutChecksRunsNone(t *testing.T) {
	c := newCheckEnv(t, "subprocess")
	c.cfg.Reviewer = &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "codex"}}
	if l := c.w.newReviewLoop(&github.Issue{Number: matrixIssue}, testTask("p"), c.dir, "b", testPRURL, discardLogger()); l == nil || l.newChecks != nil {
		t.Fatalf("review loop = %+v, want one without host checks", l)
	}
	c.checks(c.check("test", "pass"))
	l := c.w.newReviewLoop(&github.Issue{Number: matrixIssue}, testTask("p"), c.dir, "b", testPRURL, discardLogger())
	if l == nil || l.newChecks == nil {
		t.Fatal("review loop without host checks")
	}
	if checks := l.newChecks(nil, 0); checks != nil {
		t.Fatalf("checks for round 0 = %+v", checks)
	}
	if checks := c.w.newReviewChecks(discardLogger(), nil, "p", c.dir, "b", nil, 1); checks != nil {
		t.Fatalf("checks without an issue = %+v", checks)
	}
}
