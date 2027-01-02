package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/testcmd"
)

func lateModelReviewerPeer(c testcmd.Command) int {
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	send := func(msg map[string]any) { msg["jsonrpc"] = "2.0"; testcmd.Must(out.Encode(msg)) }
	model := testcmd.Read(c.File("default-model"))
	options := func(model string) map[string]any {
		settings := []map[string]string{{"id": "mode", "currentValue": "plan"}, {"id": "effort", "currentValue": "high"}}
		if model != "" {
			settings = append(settings, map[string]string{"id": "model", "currentValue": model})
		}
		return map[string]any{"sessionId": "review", "configOptions": settings}
	}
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
			testcmd.Append(c.File("starts"), "start\n")
			result = map[string]int{"protocolVersion": 1}
		case "session/new":
			result = options(model)
		case "session/set_config_option":
			model = f.Params.Value
			result = options(model)
		case "session/prompt":
			if model == "" {
				model = testcmd.Read(c.File("late-model"))
				update := options(model)
				update["sessionUpdate"] = "config_option_update"
				send(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": "review", "update": update}})
			}
			testcmd.Append(c.File("prompted-models"), model+"\n")
			if model == "m2" {
				var reply map[string]any
				testcmd.Must(json.Unmarshal([]byte(acpQuotaErrorJSON), &reply))
				reply["id"] = f.ID
				send(reply)
				continue
			}
			result = map[string]string{"stopReason": "max_tokens"}
		default:
			continue
		}
		send(map[string]any{"id": f.ID, "result": result})
	}
}

type lateReview struct {
	*launchRace
	loop     *recordedLoop
	program  string
	deadline time.Time
}

func (r *lateReview) report(model string) {
	testcmd.Write(filepath.Join(filepath.Dir(r.program), "default-model"), model)
}

func (r *lateReview) attempt() error {
	r.t.Helper()
	ctx, l := context.Background(), r.loop
	turn := newReviewerTurn(l.reviewerCfg, r.live)
	a := reviewAssignment{repoRoot: l.repoRoot, skill: l.reviewerCfg.ReviewSkill(), logger: discardLogger(), workDir: l.workDir,
		issue: l.issue, prURL: l.prURL, branch: l.branch, head: gitFixture(r.t, l.workDir, "rev-parse", "HEAD"), round: 1, maxRounds: 3}
	prepared, err := l.prepareAssignment(ctx, a, turn.agent)
	if err != nil {
		r.t.Fatal(err)
	}
	_, err = prepared.run(turn.enter(ctx), a, l.routes())
	return err
}

func (r *lateReview) wantCalls(starts int, prompted ...string) {
	r.t.Helper()
	if got := len(peerLines(r.program, "starts")); got != starts {
		r.t.Fatalf("handshakes = %d, want %d", got, starts)
	}
	if got := peerLines(r.program, "prompted-models"); !slices.Equal(got, prompted) {
		r.t.Fatalf("prompted models = %q, want %q", got, prompted)
	}
}

func newLateReview(t *testing.T, coderProvesModel bool) *lateReview {
	t.Helper()
	race, loop, _ := launchRaceLoop(t, "acp")
	r := &lateReview{launchRace: race, loop: loop, program: testcmd.Install(t, race.programs["antigravity"], "acp-late-model")}
	r.programs["antigravity"] = r.program
	testcmd.Write(filepath.Join(filepath.Dir(r.program), "late-model"), "m2")
	r.report("m1")
	r.set(config.AgentReviewer, "antigravity", "")
	r.set(config.AgentCoder, "antigravity", "m2")
	if err := r.attempt(); err == nil || refusedBeforeCall(err) {
		t.Fatalf("review with the default = %v", err)
	}
	r.set(config.AgentReviewer, "antigravity", "m2")
	if _, quota := runner.AsQuotaError(r.attempt()); !quota {
		t.Fatal("the second model did not reach its quota")
	}
	r.deadline = r.pauses.Status("antigravity").NextAttempt
	if coderProvesModel {
		r.set(config.AgentCoder, "antigravity", "m1")
		permit, ok := r.pauses.TryAcquireCall(r.gate.coderCall(nil))
		if !ok || !permit.ValidFor("m1") {
			t.Fatal("the coder has no early attempt")
		}
		permit.Done(nil)
	} else {
		r.set(config.AgentReviewer, "antigravity", "m1")
	}
	r.set(config.AgentReviewer, "antigravity", "")
	r.wantCalls(2, "m1", "m2")
	return r
}

func (r *lateReview) wantCoderReady(provesModel bool) {
	r.t.Helper()
	if !provesModel {
		r.set(config.AgentCoder, "antigravity", "m3")
	}
	if ready, _, _ := r.gate.DispatchReady(); !ready {
		r.t.Fatal("the unconfirmed reviewer withholds the coder")
	}
}

func TestReviewWithoutAConfirmedModelWaitsForThePause(t *testing.T) {
	for name, provesModel := range map[string]bool{"early attempt": false, "model proven by the coder": true} {
		t.Run(name, func(t *testing.T) {
			wait := func(t *testing.T) (*lateReview, <-chan reviewOutcome) {
				r := newLateReview(t, provesModel)
				r.report("")
				done := startReview(t, r.loop.reviewLoop)
				r.asleepUntil(1, r.deadline)
				r.wantCalls(3, "m1", "m2")
				if st := r.pauses.Status("antigravity"); !st.Paused || st.Probing || !st.NextAttempt.Equal(r.deadline) {
					t.Fatalf("pause = %+v, want it until %v", st, r.deadline)
				}
				r.wantCoderReady(provesModel)
				return r, done
			}
			t.Run("deadline", func(t *testing.T) {
				r, _ := wait(t)
				r.clock.advance(r.deadline)
				waitFor(t, "the next pause", func() bool { return r.pauses.Status("antigravity").NextAttempt.After(r.deadline) })
				r.asleepUntil(1, r.pauses.Status("antigravity").NextAttempt)
				r.wantCalls(4, "m1", "m2", "m2")
				r.wantNoSubmissions()
			})
			t.Run("switch to the available model", func(t *testing.T) {
				r, done := wait(t)
				r.set(config.AgentReviewer, "antigravity", "m1")
				if got := receiveOutcome(t, done); got != reviewEscalated {
					t.Fatalf("outcome = %v", got)
				}
				r.wantCalls(4, "m1", "m2", "m1")
			})
			t.Run("confirmed default", func(t *testing.T) {
				r := newLateReview(t, provesModel)
				if err := r.attempt(); err == nil || refusedBeforeCall(err) {
					t.Fatalf("review with a confirmed default = %v", err)
				}
				r.wantCalls(3, "m1", "m2", "m1")
			})
		})
	}
}

func TestReviewWithoutAReportedModelRunsOutsideThePause(t *testing.T) {
	r, l, _ := launchRaceLoop(t, "acp")
	late := &lateReview{launchRace: r, loop: l, program: testcmd.Install(t, r.programs["antigravity"], "acp-late-model")}
	r.programs["antigravity"] = late.program
	testcmd.Write(filepath.Join(filepath.Dir(late.program), "late-model"), "m1")
	late.report("")
	r.set(config.AgentReviewer, "antigravity", "")
	for i := 0; i < 2; i++ {
		if err := late.attempt(); err == nil || refusedBeforeCall(err) {
			t.Fatalf("review without a reported model = %v", err)
		}
	}
	late.wantCalls(2, "m1", "m1")
}
