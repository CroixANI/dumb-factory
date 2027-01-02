package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/launch"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

type messageHook struct {
	slog.Handler
	message string
	run     func()
}

func (h messageHook) Enabled(context.Context, slog.Level) bool { return true }

func (h messageHook) Handle(_ context.Context, record slog.Record) error {
	if record.Message == h.message {
		h.run()
	}
	return nil
}

type launchRace struct {
	*liveReviewer
	runtimeRoot  string
	programs     map[string]string
	prepared     func()
	authorized   int
	preparations int
}

func newLaunchRace(t *testing.T, r *liveReviewer, transport string) *launchRace {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, store.DirPerm); err != nil {
		t.Fatal(err)
	}
	mode := "drain-reviewer"
	if transport == "acp" {
		mode = "acp"
	}
	race := &launchRace{liveReviewer: r, runtimeRoot: root, prepared: func() {}, programs: map[string]string{
		"antigravity": testcmd.Install(t, filepath.Join(t.TempDir(), "old"), mode),
		"claude":      testcmd.Install(t, filepath.Join(t.TempDir(), "new"), "drain-reviewer"),
	}}
	r.gate.authorize = func(context.Context, github.Issue) error { race.authorized++; return nil }
	return race
}

func (r *launchRace) started(provider string) bool {
	program := r.programs[provider]
	return testcmd.Exists(program+".args") || testcmd.Exists(filepath.Join(filepath.Dir(program), "reviews"))
}

func (r *launchRace) ready() {
	r.preparations++
	if r.preparations == 1 {
		r.prepared()
	}
}

func (r *launchRace) headless(agent config.AgentConfig, _ int) runner.Reviewer {
	return r.gate.gateReviewer(&runner.SubprocessReviewer{Provider: agent.Provider, Binary: r.programs[agent.Provider], Model: agent.Model,
		SuppressStderr: true, Logger: slog.New(messageHook{Handler: discardLogger().Handler(), message: "starting reviewer subprocess", run: r.ready})})
}

func (r *launchRace) acp(ctx context.Context, p preparedReview) (*runner.ReviewResult, error) {
	i := p.inventory
	scope := store.AttemptScope{Repository: i.repo, Issue: i.issue, Role: "reviewer", Round: i.round, Run: "race", Base: i.base, Head: i.head}
	return p.reviewACP(ctx, r.gate, r.runtimeRoot, scope, p.agent, func(ctx context.Context, a acp.Attempt, args ...string) (*exec.Cmd, error) {
		a.Binary = r.programs[p.agent.Provider]
		cmd, err := acp.NativeCommand(ctx, a, args...)
		r.ready()
		return cmd, err
	})
}

func (r *launchRace) wantNoSubmissions() {
	r.t.Helper()
	left, err := filepath.Glob(filepath.Join(r.runtimeRoot, "attempt-*"))
	if err != nil || len(left) != 0 {
		r.t.Errorf("submission directories = %v, %v; want none", left, err)
	}
}

func oldReviewerConfig(transport string) *config.Config {
	cfg := liveReviewerConfig()
	cfg.Reviewer.AgentConfig = config.AgentConfig{Provider: "antigravity", Transport: transport, Model: "m1"}
	return cfg
}

func launchRaceLoop(t *testing.T, transport string) (*launchRace, *recordedLoop, *fakeGH) {
	t.Helper()
	requireProcessTier(t)
	cfg := oldReviewerConfig(transport)
	r := newLaunchRace(t, newLiveReviewer(t, cfg), transport)
	gh := &fakeGH{}
	l := r.loop(gh)
	l.reviewerCfg, l.newReviewer, l.reviewACP, l.prepareReview = cfg.Reviewer, r.headless, r.acp, nil
	l.workDir = generateHeadlessFixture(t, 64<<10)
	reviewGit(t, l.workDir, "branch", "-m", l.branch)
	reviewGit(t, l.workDir, "remote", "add", "origin", "https://github.com/o/r.git")
	gh.initialHead = gitFixture(t, l.workDir, "rev-parse", "HEAD")
	base := gitFixture(t, l.workDir, "rev-parse", reviewBaseRef)
	l.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
		s, err := gh.snapshot(ctx, repo, url)
		s.BaseSHA = base
		return s, err
	}
	return r, l, gh
}

func TestSwitchDuringPreparationStartsOnlyTheNewReviewer(t *testing.T) {
	for _, transport := range []string{"headless", "acp"} {
		t.Run(transport, func(t *testing.T) {
			r, l, gh := launchRaceLoop(t, transport)
			permit, ok := r.pauses.TryAcquire("antigravity", roleReview)
			if !ok {
				t.Fatal("the former provider is not available")
			}
			permit.Done(&runner.QuotaError{Provider: "antigravity", Reason: runner.QuotaReasonUsageLimit, ResetAt: r.clock.Now().Add(time.Hour)})
			r.clock.advance(r.clock.Now().Add(time.Hour))
			r.prepared = func() {
				if !r.pauses.Status("antigravity").Probing {
					t.Error("the prepared review holds no probe")
				}
				r.set(config.AgentReviewer, "claude", "m2")
			}
			env := startTeleEnv(t, 1, nil)
			tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
			tr.noteWait(time.Minute)

			if got := l.run(withTrace(context.Background(), tr)); got != reviewApproved {
				t.Fatalf("outcome = %v (%s)", got, l.escalation)
			}
			if r.started("antigravity") || !r.started("claude") {
				t.Errorf("former reviewer started = %t, new reviewer started = %t", r.started("antigravity"), r.started("claude"))
			}
			if r.authorized != 2 || r.preparations != 2 {
				t.Errorf("authorizations = %d, preparations = %d, want 2 and 2", r.authorized, r.preparations)
			}
			if st := r.pauses.Status("antigravity"); !st.Paused || st.Probing || !r.pauses.Available("antigravity") {
				t.Errorf("former provider = %+v, want its probe returned", st)
			}
			if len(gh.comments) != 1 || !strings.Contains(gh.comments[0], "round 1/3") || !strings.Contains(gh.comments[0], "claude (m2)") || gh.readies != 1 {
				t.Errorf("comments = %q, readies = %d", gh.comments, gh.readies)
			}
			r.wantNoSubmissions()
			tr.finishIssue(ResultHandoff)
			steps := env.runs()[0].Steps
			if len(steps) != 1 || steps[0].Provider != "claude" || steps[0].Attempt != 1 || steps[0].Round != 1 || steps[0].WaitMS != time.Minute.Milliseconds() {
				t.Errorf("steps = %+v, want one review by the new reviewer", steps)
			}
		})
	}
}

func TestSwitchDuringPreparationRechecksThePullRequest(t *testing.T) {
	for _, transport := range []string{"headless", "acp"} {
		t.Run(transport, func(t *testing.T) {
			r, l, gh := launchRaceLoop(t, transport)
			closed := false
			snapshot := l.snapshot
			l.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
				s, err := snapshot(ctx, repo, url)
				if closed {
					s.State = "CLOSED"
				}
				return s, err
			}
			r.prepared = func() {
				closed = true
				r.set(config.AgentReviewer, "claude", "m2")
			}
			if got := l.run(context.Background()); got != reviewClosed {
				t.Fatalf("outcome = %v (%s)", got, l.escalation)
			}
			if r.started("antigravity") || r.started("claude") || len(gh.comments) != 0 || gh.readies != 0 {
				t.Errorf("a closed pull request was reviewed: comments = %q, readies = %d", gh.comments, gh.readies)
			}
		})
	}
}

func TestSwitchAfterTheStartKeepsTheRunningReviewer(t *testing.T) {
	for _, tc := range []struct {
		transport string
		want      reviewOutcome
	}{{"headless", reviewApproved}, {"acp", reviewEscalated}} {
		t.Run(tc.transport, func(t *testing.T) {
			r, l, _ := launchRaceLoop(t, tc.transport)
			env := startTeleEnv(t, 1, nil)
			tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
			var once sync.Once
			ctx, _ := launch.Track(withTrace(context.Background(), tr), func() {
				once.Do(func() { r.set(config.AgentReviewer, "claude", "m2") })
			})
			if got := l.run(ctx); got != tc.want {
				t.Fatalf("outcome = %v (%s), want %v", got, l.escalation, tc.want)
			}
			if !r.started("antigravity") || r.started("claude") || r.authorized != 1 {
				t.Errorf("former reviewer started = %t, new reviewer started = %t, authorizations = %d", r.started("antigravity"), r.started("claude"), r.authorized)
			}
			tr.finishIssue(ResultHandoff)
			if steps := env.runs()[0].Steps; len(steps) != 1 || steps[0].Provider != "antigravity" || steps[0].Settings == nil || *steps[0].Settings != (store.AgentSettings{Model: "m1"}) {
				t.Errorf("steps = %+v, want the started review", steps)
			}
		})
	}
}

func TestAdmittedResumeSwitchedDuringPreparationStartsOnlyTheNewReviewer(t *testing.T) {
	for _, transport := range []string{"headless", "acp"} {
		t.Run(transport, func(t *testing.T) {
			f, wt, _ := newResumeACPFixture(t)
			cfg := oldReviewerConfig(transport)
			r := newLaunchRace(t, newLiveReviewer(t, cfg), transport)
			f.step.Config.Reviewer = cfg.Reviewer
			f.step.agents, f.step.NewReviewer, f.step.reviewACP, f.step.WaitProvider = r.live, r.headless, r.acp, r.gate.waitAvailable
			r.prepared = func() { r.set(config.AgentReviewer, "claude", "m2") }
			before := f.auths
			res := ResumeStepResult{}
			f.step.review(context.Background(), discardLogger(), f.in, wt, &res)
			wantOutcome(t, res, ResumeStepDone, "")
			if r.started("antigravity") || !r.started("claude") {
				t.Errorf("former reviewer started = %t, new reviewer started = %t", r.started("antigravity"), r.started("claude"))
			}
			if res.Calls != 1 || res.Waits != 0 || res.Provider != "claude" || res.Model != "m2" || f.auths-before != 3 || r.authorized != 2 {
				t.Errorf("result = %+v, rechecks = %d, authorizations = %d", res, f.auths-before, r.authorized)
			}
			r.wantNoSubmissions()
		})
	}
}

func handshakeReviewerPeer(c testcmd.Command) int {
	testcmd.Write(c.Path+".args", "")
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	for {
		var f coderPeerFrame
		err := in.Decode(&f)
		if errors.Is(err, io.EOF) {
			return 0
		}
		testcmd.Must(err)
		var result any
		switch f.Method {
		case "initialize":
			holdFixture(c)
			result = map[string]int{"protocolVersion": 1}
		case "session/new":
			result = map[string]any{"sessionId": "review", "configOptions": []map[string]string{
				{"id": "mode", "currentValue": "plan"}, {"id": "model", "currentValue": "m1"}, {"id": "effort", "currentValue": "high"},
			}}
		case "session/prompt":
			testcmd.Write(c.File("prompted"), "")
			return 1
		default:
			continue
		}
		testcmd.Must(out.Encode(map[string]any{"jsonrpc": "2.0", "id": f.ID, "result": result}))
	}
}

func TestSwitchDuringTheReviewHandshakeStartsTheNewReviewer(t *testing.T) {
	r, l, gh := launchRaceLoop(t, "acp")
	dir := filepath.Dir(r.programs["antigravity"])
	r.programs["antigravity"] = testcmd.Install(t, r.programs["antigravity"], "acp-handshake")
	env := startTeleEnv(t, 1, nil)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
	tr.noteWait(time.Minute)
	done := make(chan reviewOutcome, 1)
	go func() { done <- l.run(withTrace(context.Background(), tr)) }()
	waitFor(t, "the handshake", func() bool { return testcmd.Exists(filepath.Join(dir, "holding")) })
	r.set(config.AgentReviewer, "claude", "m2")
	testcmd.Write(filepath.Join(dir, "release"), "")
	if got := receiveOutcome(t, done); got != reviewApproved {
		t.Fatalf("outcome = %v (%s)", got, l.escalation)
	}
	if testcmd.Exists(filepath.Join(dir, "prompted")) || !r.started("claude") || r.authorized != 2 {
		t.Errorf("former reviewer prompted = %t, new reviewer started = %t, authorizations = %d", testcmd.Exists(filepath.Join(dir, "prompted")), r.started("claude"), r.authorized)
	}
	if len(gh.comments) != 1 || !strings.Contains(gh.comments[0], "round 1/3") || !strings.Contains(gh.comments[0], "claude (m2)") {
		t.Errorf("comments = %q", gh.comments)
	}
	r.wantNoSubmissions()
	tr.finishIssue(ResultHandoff)
	steps := env.runs()[0].Steps
	if len(steps) != 1 || steps[0].Provider != "claude" || steps[0].Attempt != 1 || steps[0].WaitMS != time.Minute.Milliseconds() {
		t.Errorf("steps = %+v, want one review by the new reviewer", steps)
	}
}
