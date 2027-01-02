package delivery

import (
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/testcmd"
)

const familyModel, fullModel = "gemini-4-neon", "gemini-4-neon-high"

type twoPeers struct {
	*liveFix
	second   string
	deadline time.Time
}

func peerLines(binary, file string) []string {
	path := filepath.Join(filepath.Dir(binary), file)
	if !testcmd.Exists(path) {
		return nil
	}
	return strings.Fields(testcmd.Read(path))
}

func (p *twoPeers) first() string { return filepath.Join(p.liveCoder.bin, "agy") }

func (p *twoPeers) offer(binary string, models ...string) {
	testcmd.Write(filepath.Join(filepath.Dir(binary), "offered-models"), strings.Join(models, " "))
}

func (p *twoPeers) reload(binary, model string) {
	p.setupEnv.t.Helper()
	reloaded := *p.cfg
	reloaded.Coder = p.live.Snapshot().Coder.Settings.AgentConfig()
	reloaded.Coder.Binary, reloaded.Coder.Model = binary, model
	if _, err := p.live.Reload(&reloaded); err != nil {
		p.setupEnv.t.Fatal(err)
	}
}

func (p *twoPeers) runSession() error {
	p.setupEnv.t.Helper()
	turn := p.gate.coderTurn(p.ctx)
	session := turn.bind(p.loop.openSession(p.ctx, turn.agent, p.loop.branch, p.head))
	_, err := session.run(turn.enter(p.ctx), stepCheckRepair, matrixIssue, p.dir, p.loop.branch, p.head, "repair", func(context.Context) error { return nil })
	if closed := session.close(); closed != nil {
		p.setupEnv.t.Fatal(closed)
	}
	gitFixture(p.setupEnv.t, p.dir, "reset", "-q", "--hard", p.head)
	return err
}

func newTwoPeers(t *testing.T, model string) *twoPeers {
	t.Helper()
	coder := acpCoder()
	coder.Model, coder.Effort = model, "high"
	p := &twoPeers{liveFix: newLiveFix(t, coder), second: filepath.Join(t.TempDir(), "agy")}
	testcmd.Install(t, p.second, "live-coder", "agy")
	p.offer(p.second, familyModel)
	return p
}

func newUnprovenPeer(t *testing.T, offered ...string) *twoPeers {
	t.Helper()
	p := newTwoPeers(t, "former")
	p.offer(p.first(), offered...)
	p.pauseCoder("antigravity")
	p.deadline = p.gate.pauses.Status("antigravity").NextAttempt
	p.use("agy", "acp", fullModel)
	if err := p.runSession(); err != nil {
		t.Fatal(err)
	}
	p.reload(p.second, fullModel)
	return p
}

func (p *twoPeers) wantNoCall() {
	p.setupEnv.t.Helper()
	if calls := peerLines(p.second, "calls"); len(calls) != 0 {
		p.setupEnv.t.Fatalf("the second peer was called during the pause: %q", calls)
	}
	if st := p.gate.pauses.Status("antigravity"); !st.Paused || !st.NextAttempt.Equal(p.deadline) {
		p.setupEnv.t.Fatalf("pause = %+v, want it until %v", st, p.deadline)
	}
}

func (p *twoPeers) wantRepairReady(ready bool) {
	p.setupEnv.t.Helper()
	pin := p.live.Snapshot().Coder.Settings.AgentConfig()
	for _, pinned := range []*config.AgentConfig{nil, &pin} {
		monitor := &PendingReadyPR{gate: p.gate, coder: pinned}
		got, next := monitor.CoderReady()
		if got != ready || !ready && !next.Equal(p.deadline) {
			p.setupEnv.t.Fatalf("repair with pin %v: ready = %t at %v, want %t", pinned, got, next, ready)
		}
	}
	if dispatch, _, _ := p.gate.DispatchReady(); !dispatch {
		p.setupEnv.t.Fatal("the ACP implementation cannot verify its model")
	}
}

func (p *twoPeers) holdProbe() *runner.Permit {
	p.setupEnv.t.Helper()
	pauses := p.gate.pauses
	pauses.SelectModel(config.AgentReviewer, "antigravity", "other")
	pauses.SelectModel(config.AgentReviewer, "antigravity", "another")
	probe, ok := pauses.TryAcquireCall(runner.PauseCall{Provider: "antigravity", Agent: config.AgentReviewer, Model: "another"})
	if !ok || !probe.Probe() {
		p.setupEnv.t.Fatalf("probe of the reviewer = %+v", probe)
	}
	return probe
}

func TestHeadlessStepsWaitForAnUnprovenModelUnderACP(t *testing.T) {
	for name, offered := range map[string][]string{"family proven": {familyModel}, "full name proven": {familyModel, fullModel}} {
		t.Run(name, func(t *testing.T) {
			t.Run("archive", func(t *testing.T) {
				p := newUnprovenPeer(t, offered...)
				a := newLiveArchiveOn(t, p.liveIssue)
				waiting := make(chan struct{})
				a.runner.logger = slog.New(loggedHook{Handler: discardLogger().Handler(), message: "archive paused by provider quota; keeping worktree and leaving milestone open", run: func() { close(waiting) }})
				probe := p.holdProbe()
				a.start(p.ctx)
				select {
				case <-waiting:
				case got := <-a.done:
					t.Fatalf("archive during the probe = %+v, calls of the second peer = %q", got, peerLines(p.second, "calls"))
				case <-time.After(30 * time.Second):
					t.Fatal("the archive did not wait")
				}
				p.wantNoCall()
				probe.Release()
				p.asleep()
				p.wantNoCall()
				if a.created() != "" {
					t.Fatal("the archive was published during the pause")
				}
				p.clock.advance(p.deadline)
				if got := receiveOutcome(t, a.done); got.err != nil || got.pr.Number == 0 {
					t.Fatalf("archive after the deadline = %+v", got)
				}
				if calls := peerLines(p.second, "calls"); len(calls) != 1 || len(peerLines(p.second, "turns")) != 0 {
					t.Fatalf("calls of the second peer = %q", calls)
				}
			})
			t.Run("CI", func(t *testing.T) {
				p := newUnprovenPeer(t, offered...)
				c := newLiveCIOn(t, newCICheckFixture(t), p.liveCoder)
				probe := p.holdProbe()
				for _, step := range []string{"probe", "pause"} {
					c.start()
					c.want("", 0, "")
					p.wantNoCall()
					if c.remoteHead() != c.head {
						t.Fatalf("%s: a fix was pushed during the pause", step)
					}
					probe.Release()
				}
				p.wantRepairReady(false)
				p.clock.advance(p.deadline)
				p.wantRepairReady(true)
				c.start()
				c.want("", 1, "")
				if calls := peerLines(p.second, "calls"); len(calls) != 1 || c.remoteHead() == c.head {
					t.Fatalf("calls of the second peer = %q, head = %s", calls, c.remoteHead())
				}
			})
			t.Run("conflict", func(t *testing.T) {
				p := newUnprovenPeer(t, offered...)
				var pushes []string
				dir, _, _ := newAdjacentTaskRepo(t, "feat/issue-70-x")
				r := pausedRealRepairer(t, dir, "feat/issue-70-x", nil, &pushes).resumeAfterPause(p.gate, nil)
				calls := 0
				r.newCoder = func(int) runner.Coder {
					return gatedCoder{gate: p.gate, provider: "agy", role: roleConflict, inner: turnCoder(func(_ context.Context, _, dir string) (*runner.CoderResult, error) {
						calls++
						writeFixture(t, dir, fixtureTasks, fixtureTaskList("3.5", "3.6"))
						return &runner.CoderResult{Status: "success", Branch: strPtr("feat/issue-70-x")}, nil
					})}
				}
				done := make(chan gateResult, 1)
				go func() { done <- r.ensureClean(p.ctx, nil) }()
				p.asleep()
				if calls != 0 || len(pushes) != 0 {
					t.Fatalf("calls = %d, pushes = %v during the pause", calls, pushes)
				}
				p.clock.advance(p.deadline)
				if got := receiveOutcome(t, done); got != gateRepaired || calls != 1 || len(pushes) != 1 {
					t.Fatalf("conflict after the deadline = %v, calls = %d, pushes = %v", got, calls, pushes)
				}
			})
			t.Run("review fix without sessions", func(t *testing.T) {
				p := newUnprovenPeer(t, offered...)
				p.loop.openSession = nil
				p.review()
				p.asleep()
				p.wantNoCall()
				if len(p.world.gh.pushes) != 0 {
					t.Fatalf("pushes = %v during the pause", p.world.gh.pushes)
				}
				p.clock.advance(p.deadline)
				p.want(reviewApproved)
				if calls := peerLines(p.second, "calls"); len(calls) != 1 || len(peerLines(p.second, "turns")) != 0 {
					t.Fatalf("calls of the second peer = %q", calls)
				}
			})
			t.Run("check repair of a CI fix", func(t *testing.T) {
				p := newUnprovenPeer(t, offered...)
				p.cfg.Repository.Checks = []config.Check{(&checkEnv{setupEnv: p.setupEnv}).check("first", "fail-once")}
				checks := p.w.newCIChecks(discardLogger(), p.loop.issue, "fix", p.dir, p.loop.branch, 1)
				checks.recheckPublished = func(context.Context) error { return nil }
				done := make(chan error, 1)
				go func() { _, err := checks.checkHead(p.ctx, p.head, ""); done <- err }()
				p.asleep()
				p.wantNoCall()
				p.clock.advance(p.deadline)
				if err := receiveOutcome(t, done); err != nil {
					t.Fatal(err)
				}
				if calls := peerLines(p.second, "calls"); len(calls) != 1 || checks.repairs != 1 {
					t.Fatalf("calls of the second peer = %q, repairs = %d", calls, checks.repairs)
				}
			})
		})
	}
}

func TestReadyRepairOfAnUnprovenModelWaitsForItsDeadline(t *testing.T) {
	p := newUnprovenPeer(t, familyModel)
	var monitor readypr.Monitor = &PendingReadyPR{gate: p.gate}
	if ready, next := monitor.CoderReady(); ready || !next.Equal(p.deadline) {
		t.Fatalf("repair = %t at %v, want it at %v", ready, next, p.deadline)
	}
	if err := p.runSession(); err != nil {
		t.Fatalf("the ACP session with a proven model = %v", err)
	}
	if got := peerLines(p.second, "prompted-models"); !slices.Equal(got, []string{familyModel}) {
		t.Fatalf("prompted models = %q", got)
	}
	if ready, _ := monitor.CoderReady(); !ready {
		t.Fatal("the repair waits although its binary and name mean a proven model")
	}
}

func TestKnownModelOfOneBinaryGetsItsEarlyAttempt(t *testing.T) {
	p := newTwoPeers(t, fullModel)
	p.offer(p.first(), familyModel, fullModel)
	if err := p.runSession(); err != nil {
		t.Fatal(err)
	}
	p.reload(p.second, fullModel)
	testcmd.Write(filepath.Join(filepath.Dir(p.second), "agy.plan"), liveQuota)
	if _, quota := runner.AsQuotaError(p.runSession()); !quota {
		t.Fatal("the second peer did not reach its quota")
	}
	before := p.gate.pauses.Status("antigravity")
	p.reload("agy", fullModel)
	if ready, _, _ := p.gate.DispatchReady(); ready {
		t.Fatal("a binary-only change created an early attempt")
	}
	p.use("agy", "acp", "other")
	p.reload(p.second, fullModel)
	if ready, _, _ := p.gate.DispatchReady(); ready {
		t.Fatal("the exhausted model got an early attempt")
	}
	p.use("agy", "acp", "other")
	p.reload("agy", fullModel)
	if ready, _, _ := p.gate.DispatchReady(); !ready {
		t.Fatal("the known independent model has no early attempt")
	}
	if err := p.runSession(); err != nil {
		t.Fatalf("early attempt = %v", err)
	}
	if got := peerLines(p.first(), "prompted-models"); !slices.Equal(got, []string{fullModel, fullModel}) {
		t.Fatalf("prompted models = %q", got)
	}
	if after := p.gate.pauses.Status("antigravity"); after != before {
		t.Fatalf("pause = %+v, want %+v", after, before)
	}
	p.reload(p.second, fullModel)
	if ready, _, _ := p.gate.DispatchReady(); ready {
		t.Fatal("the success admitted the exhausted model of the second peer")
	}
}
