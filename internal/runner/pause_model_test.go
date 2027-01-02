package runner

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/config"
)

const (
	oldModel   = "sonnet"
	newModel   = "opus"
	thirdModel = "haiku"
	aliasModel = newModel + "-high"
)

func onBinary(call PauseCall, binary string) PauseCall {
	call.Transport, call.Binary = "acp", binary
	return call
}

func reviewCall(model string) PauseCall {
	return PauseCall{Provider: ProviderClaude, Role: "review", Agent: config.AgentReviewer, Model: model}
}

func fixCall(model string) PauseCall {
	return PauseCall{Provider: ProviderClaude, Role: "fix", Agent: config.AgentCoder, Model: model}
}

func modelPause(t *testing.T) (*PauseCoordinator, *fakeClock, *eventRecorder) {
	t.Helper()
	c, clk, rec := newTestCoordinator(t)
	c.SelectModel(config.AgentReviewer, ProviderClaude, oldModel)
	c.SelectModel(config.AgentCoder, ProviderClaude, oldModel)
	admit(t, c, reviewCall(oldModel), false).Done(quotaErr(pauseStart.Add(time.Hour)))
	return c, clk, rec
}

func admit(t *testing.T, c *PauseCoordinator, call PauseCall, probe bool) *Permit {
	t.Helper()
	if !c.AvailableCall(call) {
		t.Fatalf("%+v is not available", call)
	}
	p, ok := c.TryAcquireCall(call)
	if !ok || p.Probe() != probe {
		t.Fatalf("admission of %+v = %+v, want probe=%v", call, p, probe)
	}
	return p
}

func refuse(t *testing.T, c *PauseCoordinator, calls ...PauseCall) {
	t.Helper()
	for _, call := range calls {
		if c.AvailableCall(call) {
			t.Fatalf("%+v is available", call)
		}
		if p, ok := c.TryAcquireCall(call); ok {
			t.Fatalf("%+v was admitted: %+v", call, p)
		}
	}
}

func startCalls(ctx context.Context, c *PauseCoordinator, calls ...PauseCall) chan acquired {
	out := make(chan acquired, len(calls))
	for _, call := range calls {
		go func(call PauseCall) {
			p, err := c.AcquireCall(ctx, call)
			out <- acquired{p, err}
		}(call)
	}
	return out
}

func receive(t *testing.T, results chan acquired) acquired {
	t.Helper()
	select {
	case r := <-results:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for an admission")
		return acquired{}
	}
}

func (f *fakeClock) freshAt(deadline time.Time) (int, <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, timer := range f.timers {
		if !timer.done && timer.armedAt.Equal(f.now) && timer.at.Equal(deadline) {
			n++
		}
	}
	return n, f.armed
}

func rearm(c *PauseCoordinator, clk *fakeClock) {
	c.mu.Lock()
	defer c.mu.Unlock()
	clk.Advance(time.Second)
	c.broadcast()
}

func rearmed(t *testing.T, c *PauseCoordinator, clk *fakeClock, deadlines ...time.Time) {
	t.Helper()
	want := map[time.Time]int{}
	for _, deadline := range deadlines {
		want[deadline]++
	}
	rearm(c, clk)
	timeout := time.After(5 * time.Second)
	for deadline, count := range want {
		for {
			n, armed := clk.freshAt(deadline)
			if n == count {
				break
			}
			select {
			case <-armed:
			case <-timeout:
				t.Fatalf("%d fresh timers at %v, want %d", n, deadline, count)
			}
		}
	}
}

func advanceTo(clk *fakeClock, at time.Time) { clk.Advance(at.Sub(clk.Now())) }

func TestFakeClockFreshTimers(t *testing.T) {
	c, clk, _ := newTestCoordinator(t)
	deadline := pauseStart.Add(time.Hour)
	expect := func(step string, want int) {
		t.Helper()
		if n, _ := clk.freshAt(deadline); n != want {
			t.Fatalf("%s: %d fresh timers, want %d", step, n, want)
		}
	}
	clk.NewTimer(time.Hour)
	expect("first registration", 1)
	rearm(c, clk)
	expect("registration before the broadcast", 0)
	clk.NewTimer(time.Hour)
	expect("duration computed before the broadcast", 0)
	current := clk.NewTimer(deadline.Sub(clk.Now()))
	expect("registration after the broadcast", 1)
	current.Stop()
	expect("stopped timer", 0)
}

func TestEarlyAttemptCompetingSlotsAndRoles(t *testing.T) {
	c, clk, rec := modelPause(t)
	results := startCalls(context.Background(), c,
		reviewCall(newModel), reviewCall(newModel), fixCall(newModel), fixCall(newModel), fixCall(oldModel))
	eventually(t, "waiters armed", func() bool { return clk.pending() == 5 })
	var wg sync.WaitGroup
	for _, agent := range []config.AgentRole{config.AgentReviewer, config.AgentCoder} {
		wg.Add(1)
		go func(agent config.AgentRole) {
			defer wg.Done()
			c.SelectModel(agent, "claude", newModel)
		}(agent)
	}
	wg.Wait()
	early := receive(t, results)
	if early.err != nil || !early.p.Probe() {
		t.Fatalf("early admission = %+v", early)
	}
	noResult(t, results)
	refuse(t, c, reviewCall(newModel), fixCall(newModel), fixCall(oldModel))

	before := c.Status(ProviderClaude).NextAttempt
	early.p.Done(nil)
	for i := 0; i < 3; i++ {
		if r := receive(t, results); r.err != nil || r.p.Probe() || r.p.call.Model != newModel {
			t.Fatalf("admission after the early success = %+v", r)
		}
	}
	noResult(t, results)
	refuse(t, c, fixCall(oldModel), fixCall(thirdModel), PauseCall{Provider: ProviderClaude})
	if st := c.Status(ProviderClaude); !st.Paused || st.Probing || !st.NextAttempt.Equal(before) {
		t.Fatalf("status after the early success = %+v", st)
	}
	if got := rec.kinds(); !equalStrings(got, []string{PauseEventPaused, PauseEventProbe}) {
		t.Fatalf("events = %v", got)
	}

	rearmed(t, c, clk, before)
	noResult(t, results)
	advanceTo(clk, before)
	if r := receive(t, results); r.err != nil || !r.p.Probe() || r.p.call.Model != oldModel {
		t.Fatalf("recovery = %+v", r)
	} else {
		r.p.Done(nil)
	}
	if c.Status(ProviderClaude).Paused {
		t.Fatal("recovery did not end the pause")
	}
}

func TestEarlyAttemptGrantRules(t *testing.T) {
	type selection struct{ provider, model string }
	for _, tc := range []struct {
		name    string
		changes []selection
		call    string
		granted bool
	}{
		{"new model", []selection{{"claude", newModel}}, newModel, true},
		{"provider alias", []selection{{" CLAUDE ", newModel}}, newModel, true},
		{"other settings changed before launch", []selection{{"claude", newModel}, {"claude", newModel}}, newModel, true},
		{"repeated selection", []selection{{"claude", oldModel}}, oldModel, false},
		{"CLI default", []selection{{"claude", ""}}, "", false},
		{"exhausted model again", []selection{{"claude", newModel}, {"claude", oldModel}}, oldModel, false},
		{"former grant retired", []selection{{"claude", newModel}, {"claude", oldModel}}, newModel, false},
		{"grant replaced", []selection{{"claude", newModel}, {"claude", thirdModel}}, thirdModel, true},
		{"replaced grant retired", []selection{{"claude", newModel}, {"claude", thirdModel}}, newModel, false},
		{"return from another provider", []selection{{"codex", ""}, {"claude", newModel}}, newModel, false},
		{"provider change retires the grant", []selection{{"claude", newModel}, {"codex", newModel}}, newModel, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _ := modelPause(t)
			for _, s := range tc.changes {
				c.SelectModel(config.AgentReviewer, s.provider, s.model)
			}
			refuse(t, c, fixCall(tc.call))
			if !tc.granted {
				refuse(t, c, reviewCall(tc.call))
				return
			}
			p := admit(t, c, reviewCall(tc.call), true)
			c.SelectModel(config.AgentReviewer, ProviderClaude, tc.call)
			p.Done(errors.New("exit status 1"))
			c.SelectModel(config.AgentReviewer, ProviderClaude, tc.call)
			refuse(t, c, reviewCall(tc.call))
		})
	}

	t.Run("change before the pause", func(t *testing.T) {
		c, _, _ := newTestCoordinator(t)
		c.SelectModel(config.AgentReviewer, ProviderClaude, oldModel)
		late := admit(t, c, reviewCall(oldModel), false)
		c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
		late.Done(quotaErr(time.Time{}))
		refuse(t, c, reviewCall(newModel))
	})
}

func TestEarlyAttemptReleaseAndErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		end      func(*Permit)
		returned bool
	}{
		{"release before launch", (*Permit).Release, true},
		{"release then completion", func(p *Permit) { p.Release(); p.Done(quotaErr(time.Time{})) }, true},
		{"ordinary error", func(p *Permit) { p.Done(errors.New("exit status 1")) }, false},
		{"canceled call", func(p *Permit) { p.Done(context.Canceled) }, false},
		{"quota", func(p *Permit) { p.Done(quotaErr(time.Time{})) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, clk, _ := modelPause(t)
			c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
			before := c.Status(ProviderClaude)
			p := admit(t, c, reviewCall(newModel), true)
			changes := c.Changes()
			tc.end(p)
			select {
			case <-changes:
			default:
				t.Fatal("the end of the early attempt did not wake waiters")
			}
			if after := c.Status(ProviderClaude); after != before {
				t.Fatalf("status = %+v, want %+v", after, before)
			}
			if tc.returned {
				admit(t, c, reviewCall(newModel), true).Release()
			} else {
				refuse(t, c, reviewCall(newModel))
			}
			clk.Advance(time.Hour)
			admit(t, c, reviewCall(newModel), true).Done(nil)
			if c.Status(ProviderClaude).Paused {
				t.Fatal("ordinary recovery did not end the pause")
			}
		})
	}
}

func TestEarlyAttemptReplacedWhileInFlight(t *testing.T) {
	for name, end := range map[string]func(*Permit){
		"release": (*Permit).Release,
		"error":   func(p *Permit) { p.Done(errors.New("exit status 1")) },
		"quota":   func(p *Permit) { p.Done(quotaErr(time.Time{})) },
		"success": func(p *Permit) { p.Done(nil) },
	} {
		t.Run(name, func(t *testing.T) {
			c, _, _ := modelPause(t)
			c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
			former := admit(t, c, reviewCall(newModel), true)
			c.SelectModel(config.AgentReviewer, ProviderClaude, thirdModel)
			refuse(t, c, reviewCall(thirdModel))
			end(former)
			if name == "success" {
				admit(t, c, reviewCall(newModel), false).Release()
			} else {
				refuse(t, c, reviewCall(newModel))
			}
			admit(t, c, reviewCall(thirdModel), true).Done(nil)
		})
	}
}

func TestEarlyAttemptQuotaKeepsModelReset(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reset time.Duration
		ready time.Duration
	}{
		{"later reset", 3 * time.Hour, 3 * time.Hour},
		{"earlier reset", 30 * time.Minute, time.Hour},
		{"unknown reset", 0, time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, clk, rec := modelPause(t)
			c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
			c.SelectModel(config.AgentCoder, ProviderClaude, newModel)
			var reset time.Time
			if tc.reset > 0 {
				reset = pauseStart.Add(tc.reset)
			}
			before := c.Status(ProviderClaude)
			admit(t, c, reviewCall(newModel), true).Done(quotaErr(reset))
			if after := c.Status(ProviderClaude); after != before {
				t.Fatalf("status = %+v, want %+v", after, before)
			}
			c.SelectModel(config.AgentReviewer, ProviderClaude, oldModel)
			c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
			refuse(t, c, reviewCall(newModel), fixCall(newModel))

			results := startCalls(context.Background(), c, reviewCall(newModel))
			ready := pauseStart.Add(tc.ready)
			eventually(t, "waiter armed", func() bool { return clk.armedAt(ready) == 1 })
			clk.Advance(time.Hour)
			if tc.ready > time.Hour {
				noResult(t, results)
				admit(t, c, fixCall(oldModel), true).Done(nil)
				if got := rec.last(); got.Kind != PauseEventRecovered {
					t.Fatalf("event = %+v", got)
				}
				rearmed(t, c, clk, ready)
				noResult(t, results)
				refuse(t, c, fixCall(newModel))
				advanceTo(clk, ready)
			}
			if r := receive(t, results); r.err != nil || r.p.Probe() != (tc.ready == time.Hour) {
				t.Fatalf("admission at the reset = %+v", r)
			}
		})
	}
}

func secondPause(t *testing.T, deadline time.Duration) (*PauseCoordinator, *fakeClock, time.Time) {
	t.Helper()
	c, clk, _ := modelPause(t)
	reset := pauseStart.Add(2 * time.Hour)
	c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
	admit(t, c, reviewCall(newModel), true).Done(quotaErr(reset))
	c.SelectModel(config.AgentReviewer, ProviderClaude, oldModel)
	clk.Advance(time.Hour)
	admit(t, c, fixCall(oldModel), true).Done(nil)
	admit(t, c, fixCall(oldModel), false).Done(quotaErr(pauseStart.Add(deadline)))
	return c, clk, reset
}

func TestEarlyAttemptWaitsForResetOfFormerPause(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result error
	}{
		{"success", nil},
		{"error", errors.New("exit status 1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, clk, reset := secondPause(t, 4*time.Hour)
			before := c.Status(ProviderClaude)
			deadline := before.NextAttempt
			results := startCalls(context.Background(), c, reviewCall(newModel), fixCall(newModel))
			rearmed(t, c, clk, deadline, deadline)
			c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
			rearmed(t, c, clk, reset, deadline)
			advanceTo(clk, reset.Add(-time.Nanosecond))
			noResult(t, results)
			refuse(t, c, reviewCall(newModel), fixCall(newModel), fixCall(oldModel))

			clk.Advance(time.Nanosecond)
			early := receive(t, results)
			if early.err != nil || !early.p.Probe() || early.p.call != reviewCall(newModel) {
				t.Fatalf("admission at the reset = %+v", early)
			}
			refuse(t, c, reviewCall(newModel), fixCall(newModel), fixCall(oldModel))
			early.p.Done(tc.result)
			if after := c.Status(ProviderClaude); after != before {
				t.Fatalf("status = %+v, want %+v", after, before)
			}
			refuse(t, c, fixCall(oldModel))
			if tc.result == nil {
				if r := receive(t, results); r.err != nil || r.p.Probe() || r.p.call != fixCall(newModel) {
					t.Fatalf("admission after the early success = %+v", r)
				}
				return
			}
			refuse(t, c, reviewCall(newModel), fixCall(newModel))
			rearmed(t, c, clk, deadline)
			noResult(t, results)
			advanceTo(clk, deadline)
			if r := receive(t, results); r.err != nil || !r.p.Probe() || r.p.grant != nil {
				t.Fatalf("recovery = %+v", r)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		result error
	}{
		{"alias succeeds", nil},
		{"alias fails", errors.New("exit status 1")},
		{"alias reaches the quota", quotaErr(pauseStart.Add(3 * time.Hour))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, clk, reset := secondPause(t, 4*time.Hour)
			before := c.Status(ProviderClaude)
			alias := onBinary(reviewCall(aliasModel), "agy")
			c.SelectModel(config.AgentReviewer, ProviderClaude, aliasModel)
			c.SelectModel(config.AgentCoder, ProviderClaude, thirdModel)
			p := admit(t, c, alias, true)
			if p.ValidFor(newModel) {
				t.Fatal("the alias reached a model before its reset")
			}
			p.Release()
			if st := c.CallStatus(alias); st.Available || !st.RetryAt.Equal(reset) {
				t.Fatalf("alias = %+v, want it to wait for %v", st, reset)
			}
			admit(t, c, fixCall(thirdModel), true).Release()
			results := startCalls(context.Background(), c, alias, alias)
			rearmed(t, c, clk, reset, reset)
			noResult(t, results)
			advanceTo(clk, reset)
			early := receive(t, results)
			if early.err != nil || !early.p.Probe() || early.p.grant == nil || !early.p.ValidFor(newModel) {
				t.Fatalf("alias at the reset = %+v", early)
			}
			noResult(t, results)
			early.p.Done(tc.result)
			if after := c.Status(ProviderClaude); after != before {
				t.Fatalf("status = %+v, want %+v", after, before)
			}
			if tc.result == nil {
				if r := receive(t, results); r.err != nil || r.p.Probe() || !r.p.ValidFor(newModel) {
					t.Fatalf("admission after the early success = %+v", r)
				}
				return
			}
			rearmed(t, c, clk, before.NextAttempt)
			noResult(t, results)
			refuse(t, c, alias)
			advanceTo(clk, before.NextAttempt)
			if r := receive(t, results); r.err != nil || !r.p.Probe() || r.p.grant != nil {
				t.Fatalf("recovery = %+v", r)
			}
		})
	}

	t.Run("alias reset at the deadline", func(t *testing.T) {
		c, clk, reset := secondPause(t, 2*time.Hour)
		alias := onBinary(reviewCall(aliasModel), "agy")
		c.SelectModel(config.AgentReviewer, ProviderClaude, aliasModel)
		p := admit(t, c, alias, true)
		if p.ValidFor(newModel) {
			t.Fatal("the alias reached a model before its reset")
		}
		p.Release()
		refuse(t, c, alias)
		advanceTo(clk, reset)
		recovery := admit(t, c, alias, true)
		if recovery.grant != nil || !recovery.ValidFor(newModel) {
			t.Fatalf("recovery = %+v", recovery)
		}
		recovery.Done(nil)
		if c.Status(ProviderClaude).Paused {
			t.Fatal("the recovery did not end the pause")
		}
	})

	t.Run("another early attempt runs at the reset", func(t *testing.T) {
		c, clk, reset := secondPause(t, 4*time.Hour)
		c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
		c.SelectModel(config.AgentCoder, ProviderClaude, thirdModel)
		other := admit(t, c, fixCall(thirdModel), true)
		results := startCalls(context.Background(), c, reviewCall(newModel))
		rearmed(t, c, clk, reset)
		advanceTo(clk, reset)
		noResult(t, results)
		other.Release()
		if r := receive(t, results); r.err != nil || !r.p.Probe() || r.p.grant == nil {
			t.Fatalf("admission after the other attempt = %+v", r)
		}
	})

	t.Run("reset at the deadline", func(t *testing.T) {
		c, clk, reset := secondPause(t, 2*time.Hour)
		c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
		results := startCalls(context.Background(), c, reviewCall(newModel), fixCall(oldModel))
		rearmed(t, c, clk, reset, reset)
		noResult(t, results)
		refuse(t, c, reviewCall(newModel), fixCall(oldModel))
		advanceTo(clk, reset)
		recovery := receive(t, results)
		if recovery.err != nil || !recovery.p.Probe() || recovery.p.grant != nil {
			t.Fatalf("recovery = %+v", recovery)
		}
		noResult(t, results)
		recovery.p.Done(nil)
		if r := receive(t, results); r.err != nil || r.p.Probe() {
			t.Fatalf("admission after recovery = %+v", r)
		}
	})

	t.Run("reset after the deadline", func(t *testing.T) {
		c, clk, reset := secondPause(t, 90*time.Minute)
		c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
		advanceTo(clk, c.Status(ProviderClaude).NextAttempt)
		refuse(t, c, reviewCall(newModel))
		admit(t, c, fixCall(oldModel), true).Done(quotaErr(pauseStart.Add(3 * time.Hour)))
		advanceTo(clk, reset)
		refuse(t, c, reviewCall(newModel))
	})
}

func TestProvenNameDoesNotAdmitAnotherModelOfAnotherBinary(t *testing.T) {
	proven := func(t *testing.T, model string) (*PauseCoordinator, *fakeClock, PauseCall) {
		t.Helper()
		c, clk, _ := modelPause(t)
		first := onBinary(fixCall(aliasModel), "first")
		c.SelectModel(config.AgentCoder, ProviderClaude, aliasModel)
		p := admit(t, c, first, true)
		if !p.ValidFor(model) {
			t.Fatalf("the early attempt with %s was withheld", model)
		}
		p.Done(nil)
		return c, clk, first
	}
	for _, tc := range []struct{ name, first, second string }{
		{"independent model, then its family", aliasModel, newModel},
		{"family, then an independent model", newModel, aliasModel},
	} {
		for _, result := range []error{nil, errors.New("exit status 1"), quotaErr(time.Time{})} {
			t.Run(tc.name, func(t *testing.T) {
				c, clk, first := proven(t, tc.first)
				before := c.Status(ProviderClaude)
				second := onBinary(fixCall(aliasModel), "second")
				p := admit(t, c, second, false)
				third := onBinary(reviewCall(thirdModel), "third")
				c.SelectModel(config.AgentReviewer, ProviderClaude, thirdModel)
				probe := admit(t, c, third, true)
				if !probe.ValidFor(tc.second) || p.ValidFor(tc.second) {
					t.Fatal("the unproven model was not left to its probe")
				}
				p.Release()
				results := startCalls(context.Background(), c, second)
				noResult(t, results)
				refuse(t, c, second)
				if other := admit(t, c, first, false); !other.ValidFor(tc.first) {
					t.Fatal("the refusal blocked the proven model")
				}
				probe.Done(result)
				if after := c.Status(ProviderClaude); after != before {
					t.Fatalf("status = %+v, want %+v", after, before)
				}
				if result == nil {
					if r := receive(t, results); r.err != nil || r.p.Probe() || !r.p.ValidFor(tc.second) {
						t.Fatalf("admission after the probe = %+v", r)
					}
				} else {
					rearmed(t, c, clk, before.NextAttempt)
					noResult(t, results)
					refuse(t, c, second)
				}
				if other := admit(t, c, first, false); !other.ValidFor(tc.first) {
					t.Fatal("the result of the probe blocked the proven model")
				}
				if result == nil {
					return
				}
				advanceTo(clk, before.NextAttempt)
				if r := receive(t, results); r.err != nil || !r.p.Probe() || !r.p.ValidFor(tc.second) {
					t.Fatalf("recovery = %+v", r)
				}
			})
		}
	}

	t.Run("unused attempt of another role", func(t *testing.T) {
		c, _, _ := modelPause(t)
		c.SelectModel(config.AgentCoder, ProviderClaude, aliasModel)
		c.SelectModel(config.AgentReviewer, ProviderClaude, aliasModel)
		p := admit(t, c, onBinary(fixCall(aliasModel), "first"), true)
		if !p.ValidFor(aliasModel) {
			t.Fatal("the early attempt was withheld")
		}
		p.Done(nil)
		second := onBinary(reviewCall(aliasModel), "second")
		p = admit(t, c, second, false)
		if p.ValidFor(newModel) {
			t.Fatal("the proven name admitted another model")
		}
		p.Release()
		p = admit(t, c, second, true)
		if !p.ValidFor(newModel) {
			t.Fatal("the unused early attempt was withheld")
		}
		p.Done(errors.New("exit status 1"))
		refuse(t, c, second)
	})
	t.Run("same binary after an update", func(t *testing.T) {
		c, _, first := proven(t, aliasModel)
		if admit(t, c, first, false).ValidFor(newModel) {
			t.Fatal("the proven name admitted another model")
		}
		refuse(t, c, first)
	})
	t.Run("headless call of another binary", func(t *testing.T) {
		c, _, _ := proven(t, newModel)
		headless := fixCall(aliasModel)
		headless.Binary = "second"
		refuse(t, c, headless)
		headless.Binary = "first"
		admit(t, c, headless, false).Release()
	})
}

func TestEarlyAttemptDeadlineRaces(t *testing.T) {
	t.Run("unused grant expires", func(t *testing.T) {
		c, clk, _ := modelPause(t)
		c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
		clk.Advance(time.Hour)
		recovery := admit(t, c, fixCall(oldModel), true)
		refuse(t, c, reviewCall(newModel))
		recovery.Done(quotaErr(time.Time{}))
		if got := c.Status(ProviderClaude).NextAttempt.Sub(clk.Now()); got != PauseInitialBackoff {
			t.Fatalf("backoff = %v", got)
		}
		refuse(t, c, reviewCall(newModel))
	})
	t.Run("change at the deadline", func(t *testing.T) {
		c, clk, _ := modelPause(t)
		clk.Advance(time.Hour)
		recovery := admit(t, c, reviewCall(oldModel), true)
		c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
		refuse(t, c, reviewCall(newModel))
		recovery.Done(quotaErr(time.Time{}))
		refuse(t, c, reviewCall(newModel))
	})
	t.Run("early attempt runs past the deadline", func(t *testing.T) {
		c, clk, _ := modelPause(t)
		c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
		early := admit(t, c, reviewCall(newModel), true)
		clk.Advance(time.Hour)
		refuse(t, c, fixCall(oldModel), reviewCall(newModel))
		early.Done(nil)
		recovery := admit(t, c, fixCall(oldModel), true)
		admit(t, c, reviewCall(newModel), false).Done(nil)
		if st := c.Status(ProviderClaude); !st.Paused || !st.Probing {
			t.Fatalf("status = %+v", st)
		}
		recovery.Done(nil)
		if c.Status(ProviderClaude).Paused {
			t.Fatal("still paused after recovery")
		}
	})
	t.Run("recovery ends the admission", func(t *testing.T) {
		c, clk, _ := modelPause(t)
		c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
		admit(t, c, reviewCall(newModel), true).Done(nil)
		former := admit(t, c, reviewCall(newModel), false)
		clk.Advance(time.Hour)
		admit(t, c, reviewCall(newModel), true).Done(nil)
		pause(t, c, time.Time{})
		refuse(t, c, reviewCall(newModel))
		later := clk.Now().Add(2 * time.Hour)
		former.Done(quotaErr(later))
		if got := c.Status(ProviderClaude).NextAttempt; !got.Equal(later) {
			t.Fatalf("next attempt = %v, want %v", got, later)
		}
	})
}

func TestEarlyAttemptLateResults(t *testing.T) {
	c, clk, _ := newTestCoordinator(t)
	c.SelectModel(config.AgentReviewer, ProviderClaude, oldModel)
	var late [3]*Permit
	for i := range late {
		late[i] = admit(t, c, reviewCall(oldModel), false)
	}
	sameModel := admit(t, c, fixCall(newModel), false)
	late[0].Done(quotaErr(time.Time{}))
	c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
	late[1].Done(nil)
	extended := pauseStart.Add(2 * time.Hour)
	late[2].Done(quotaErr(extended))
	refuse(t, c, reviewCall(oldModel))
	early := admit(t, c, reviewCall(newModel), true)
	early.Done(nil)
	admitted := admit(t, c, reviewCall(newModel), false)

	later := pauseStart.Add(4 * time.Hour)
	admitted.Done(quotaErr(later))
	if got := c.Status(ProviderClaude).NextAttempt; !got.Equal(extended) {
		t.Fatalf("next attempt = %v, want %v", got, extended)
	}
	refuse(t, c, reviewCall(newModel))
	sameModel.Done(nil)
	refuse(t, c, reviewCall(newModel))
	clk.Advance(2 * time.Hour)
	refuse(t, c, reviewCall(newModel))
	admit(t, c, reviewCall(oldModel), true).Done(nil)
}

func TestEarlyAttemptOutdatedByQuotaOfItsModel(t *testing.T) {
	for _, started := range []bool{false, true} {
		c, _, _ := newTestCoordinator(t)
		c.SelectModel(config.AgentReviewer, ProviderClaude, oldModel)
		late := admit(t, c, fixCall(newModel), false)
		admit(t, c, reviewCall(oldModel), false).Done(quotaErr(time.Time{}))
		c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
		if started {
			early := admit(t, c, reviewCall(newModel), true)
			late.Done(quotaErr(time.Time{}))
			early.Done(nil)
		} else {
			late.Done(quotaErr(time.Time{}))
		}
		refuse(t, c, reviewCall(newModel))
	}
}

func TestEarlyAttemptCanceledWaiterKeepsGrant(t *testing.T) {
	c, clk, _ := modelPause(t)
	ctx, cancel := context.WithCancel(context.Background())
	results := startCalls(ctx, c, reviewCall(newModel))
	eventually(t, "waiter armed", func() bool { return clk.pending() == 1 })
	cancel()
	if r := receive(t, results); !errors.Is(r.err, context.Canceled) {
		t.Fatalf("canceled waiter = %+v", r)
	}
	c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
	if _, err := c.AcquireCall(ctx, reviewCall(newModel)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled admission = %v", err)
	}
	admit(t, c, reviewCall(newModel), true).Done(nil)
}

func TestPermitLosesItsValidityBeforeLaunch(t *testing.T) {
	late := func(t *testing.T, c *PauseCoordinator, model string) *Permit {
		return admit(t, c, fixCall(model), false)
	}
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, *PauseCoordinator, *fakeClock) (*Permit, func())
		valid   bool
	}{
		{"early attempt", func(t *testing.T, c *PauseCoordinator, _ *fakeClock) (*Permit, func()) {
			return admit(t, c, reviewCall(newModel), true), func() {}
		}, true},
		{"early attempt after a quota of its model", func(t *testing.T, c *PauseCoordinator, _ *fakeClock) (*Permit, func()) {
			same := &Permit{c: c, call: fixCall(newModel)}
			return admit(t, c, reviewCall(newModel), true), func() { same.Done(quotaErr(pauseStart.Add(3 * time.Hour))) }
		}, false},
		{"early attempt after a quota of another model", func(t *testing.T, c *PauseCoordinator, _ *fakeClock) (*Permit, func()) {
			other := &Permit{c: c, call: fixCall(thirdModel)}
			return admit(t, c, reviewCall(newModel), true), func() { other.Done(quotaErr(time.Time{})) }
		}, true},
		{"early attempt at the deadline", func(t *testing.T, c *PauseCoordinator, clk *fakeClock) (*Permit, func()) {
			return admit(t, c, reviewCall(newModel), true), func() { clk.Advance(time.Hour) }
		}, false},
		{"proven model after its quota", func(t *testing.T, c *PauseCoordinator, _ *fakeClock) (*Permit, func()) {
			admit(t, c, reviewCall(newModel), true).Done(nil)
			same := admit(t, c, reviewCall(newModel), false)
			return late(t, c, newModel), func() { same.Done(quotaErr(time.Time{})) }
		}, false},
		{"recovery", func(t *testing.T, c *PauseCoordinator, clk *fakeClock) (*Permit, func()) {
			clk.Advance(time.Hour)
			return admit(t, c, fixCall(oldModel), true), func() {}
		}, true},
		{"recovery after an extended pause", func(t *testing.T, c *PauseCoordinator, clk *fakeClock) (*Permit, func()) {
			clk.Advance(time.Hour)
			other := &Permit{c: c, call: fixCall(thirdModel)}
			return admit(t, c, fixCall(oldModel), true), func() { other.Done(quotaErr(pauseStart.Add(3 * time.Hour))) }
		}, false},
		{"ordinary call after a new pause", func(t *testing.T, c *PauseCoordinator, clk *fakeClock) (*Permit, func()) {
			clk.Advance(time.Hour)
			admit(t, c, fixCall(oldModel), true).Done(nil)
			other := late(t, c, thirdModel)
			return late(t, c, oldModel), func() { other.Done(quotaErr(time.Time{})) }
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, clk, _ := modelPause(t)
			c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
			p, change := tc.prepare(t, c, clk)
			change()
			before := c.Status(ProviderClaude)
			for i := 0; i < 2; i++ {
				if got := p.Valid(); got != tc.valid {
					t.Fatalf("valid = %t, want %t", got, tc.valid)
				}
			}
			if after := c.Status(ProviderClaude); after != before {
				t.Fatalf("status = %+v, want %+v", after, before)
			}
		})
	}
}

func TestQuotaCountsForTheReportedModel(t *testing.T) {
	c, clk, _ := newTestCoordinator(t)
	c.SelectModel(config.AgentReviewer, ProviderClaude, "")
	reset := pauseStart.Add(2 * time.Hour)
	admit(t, c, reviewCall(""), false).Done(&QuotaError{Provider: ProviderClaude, Model: newModel, ResetAt: reset})
	c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
	refuse(t, c, reviewCall(newModel), reviewCall(""))
	c.SelectModel(config.AgentReviewer, ProviderClaude, thirdModel)
	admit(t, c, reviewCall(thirdModel), true).Release()
	clk.Advance(2 * time.Hour)
	admit(t, c, reviewCall(newModel), true).Done(nil)
}

func TestModelsOfOneChangeAreStoredBeforeTheWakeUp(t *testing.T) {
	c, _, _ := modelPause(t)
	changes := c.Changes()
	seen := make(chan [2]bool, 1)
	go func() {
		<-changes
		seen <- [2]bool{c.AvailableCall(fixCall(newModel)), c.AvailableCall(reviewCall(thirdModel))}
	}()
	c.SelectModels(map[config.AgentRole]ModelSelection{
		config.AgentCoder: {Provider: "claude", Model: newModel}, config.AgentReviewer: {Provider: "claude", Model: thirdModel},
	})
	if got := <-seen; got != [2]bool{true, true} {
		t.Fatalf("grants at the wake-up = %v", got)
	}
}

func TestPermitChecksTheModelTheSessionUses(t *testing.T) {
	const alias = aliasModel
	resolved := func(call PauseCall) PauseCall { call.Transport = "acp"; return call }
	submitted := func(t *testing.T, p *Permit, model string, want bool) {
		t.Helper()
		if got := p.ValidFor(model); got != want {
			t.Fatalf("permit valid for %q = %t, want %t", model, got, want)
		}
	}
	exhausted := func(t *testing.T, c *PauseCoordinator, resetAt time.Time) {
		t.Helper()
		c.SelectModel(config.AgentReviewer, ProviderClaude, newModel)
		admit(t, c, reviewCall(newModel), true).Done(quotaErr(resetAt))
		c.SelectModel(config.AgentReviewer, ProviderClaude, alias)
	}
	t.Run("another name of the exhausted model", func(t *testing.T) {
		c, clk, _ := modelPause(t)
		exhausted(t, c, time.Time{})
		before, changes := c.Status(ProviderClaude), c.Changes()
		p := admit(t, c, resolved(reviewCall(alias)), true)
		submitted(t, p, newModel, false)
		p.Release()
		select {
		case <-changes:
		default:
			t.Fatal("the refusal did not wake waiters")
		}
		if after := c.Status(ProviderClaude); after != before {
			t.Fatalf("status = %+v, want %+v", after, before)
		}
		if st := c.CallStatus(resolved(reviewCall(alias))); st.Available || !st.RetryAt.Equal(before.NextAttempt) {
			t.Fatalf("refused name = %+v, want it to wait for the deadline", st)
		}
		c.SelectModel(config.AgentReviewer, ProviderClaude, oldModel)
		c.SelectModel(config.AgentReviewer, ProviderClaude, alias)
		refuse(t, c, resolved(reviewCall(alias)))
		clk.Advance(time.Hour)
		p = admit(t, c, resolved(reviewCall(alias)), true)
		submitted(t, p, newModel, true)
		p.Done(nil)
		if c.Status(ProviderClaude).Paused {
			t.Fatal("the recovery did not end the pause")
		}
	})
	t.Run("full name is its own model", func(t *testing.T) {
		c, _, _ := modelPause(t)
		exhausted(t, c, time.Time{})
		p := admit(t, c, resolved(reviewCall(alias)), true)
		submitted(t, p, alias, true)
		p.Done(nil)
		admit(t, c, resolved(reviewCall(alias)), false).Release()
		refuse(t, c, reviewCall(newModel))
	})
	t.Run("success counts for both names", func(t *testing.T) {
		c, _, _ := modelPause(t)
		c.SelectModel(config.AgentReviewer, ProviderClaude, alias)
		p := admit(t, c, resolved(reviewCall(alias)), true)
		submitted(t, p, newModel, true)
		p.Done(nil)
		elsewhere := resolved(fixCall(alias))
		elsewhere.Binary = "another"
		p = admit(t, c, elsewhere, false)
		admit(t, c, fixCall(newModel), false).Done(quotaErr(time.Time{}))
		submitted(t, p, newModel, false)
		p.Release()
		refuse(t, c, elsewhere)
		refuse(t, c, resolved(fixCall(alias)), fixCall(newModel))
	})
	t.Run("late quota of the session model", func(t *testing.T) {
		c, _, _ := modelPause(t)
		c.SelectModel(config.AgentReviewer, ProviderClaude, alias)
		late := &Permit{c: c, call: fixCall(newModel)}
		p := admit(t, c, resolved(reviewCall(alias)), true)
		submitted(t, p, newModel, true)
		late.Done(quotaErr(time.Time{}))
		p.Done(nil)
		refuse(t, c, resolved(reviewCall(alias)), fixCall(newModel))
	})
	for _, requested := range []string{alias, ""} {
		t.Run("model reset after the deadline for "+requested, func(t *testing.T) {
			c, clk, _ := modelPause(t)
			reset := pauseStart.Add(3 * time.Hour)
			exhausted(t, c, reset)
			clk.Advance(time.Hour)
			for _, recovered := range []bool{false, true} {
				if recovered {
					admit(t, c, fixCall(oldModel), true).Done(nil)
				}
				call := resolved(reviewCall(requested))
				if !recovered {
					p := admit(t, c, call, true)
					submitted(t, p, newModel, false)
					p.Release()
				}
				if st := c.CallStatus(call); st.Available || !st.RetryAt.Equal(reset) {
					t.Fatalf("recovered = %t: refused call = %+v, want it to wait for %v", recovered, st, reset)
				}
			}
			if requested == "" && !c.Available(ProviderClaude) {
				t.Fatal("the refused default of ACP blocks headless calls")
			}
			clk.Advance(2 * time.Hour)
			p := admit(t, c, resolved(reviewCall(requested)), false)
			submitted(t, p, newModel, true)
		})
	}
}

func TestKnownMappingDecidesTheGrantOfAnExplicitModelChange(t *testing.T) {
	exhaustedAlias := func(t *testing.T) (*PauseCoordinator, func(binary, model string)) {
		t.Helper()
		c, _, _ := newTestCoordinator(t)
		selectOn := func(binary, model string) {
			c.SelectModels(map[config.AgentRole]ModelSelection{config.AgentCoder: {Provider: "claude", Model: model, Binary: binary}})
		}
		selectOn("first", aliasModel)
		p := admit(t, c, onBinary(fixCall(aliasModel), "first"), false)
		if !p.ValidFor(aliasModel) {
			t.Fatal("the independent model was withheld")
		}
		p.Done(nil)
		selectOn("second", aliasModel)
		p = admit(t, c, onBinary(fixCall(aliasModel), "second"), false)
		if !p.ValidFor(newModel) {
			t.Fatal("the family was withheld")
		}
		p.Done(quotaErr(pauseStart.Add(time.Hour)))
		return c, selectOn
	}
	call := func(binary string) PauseCall { return onBinary(fixCall(aliasModel), binary) }

	t.Run("binary only", func(t *testing.T) {
		c, selectOn := exhaustedAlias(t)
		selectOn("first", aliasModel)
		refuse(t, c, call("first"))
	})
	t.Run("unknown mapping", func(t *testing.T) {
		c, selectOn := exhaustedAlias(t)
		selectOn("second", thirdModel)
		selectOn("third", aliasModel)
		refuse(t, c, call("third"))
	})
	t.Run("known exhausted model", func(t *testing.T) {
		c, selectOn := exhaustedAlias(t)
		selectOn("second", thirdModel)
		selectOn("second", aliasModel)
		refuse(t, c, call("second"))
		selectOn("first", aliasModel)
		refuse(t, c, call("first"))
	})
	for name, result := range map[string]error{"success": nil, "error": errors.New("exit status 1"), "quota": quotaErr(time.Time{})} {
		t.Run("known independent model, "+name, func(t *testing.T) {
			c, selectOn := exhaustedAlias(t)
			selectOn("second", thirdModel)
			selectOn("first", aliasModel)
			selectOn("second", aliasModel)
			refuse(t, c, call("second"))
			selectOn("first", aliasModel)
			p := admit(t, c, call("first"), true)
			refuse(t, c, call("first"))
			if !p.ValidFor(aliasModel) {
				t.Fatal("the known model was withheld")
			}
			p.Done(result)
			selectOn("second", aliasModel)
			selectOn("first", aliasModel)
			refuse(t, c, call("second"))
			if result == nil {
				admit(t, c, call("first"), false).Release()
			} else {
				refuse(t, c, call("first"))
			}
		})
	}
}

func TestHeadlessCallNeedsProofOfItsOwnBinaryForAResolvedName(t *testing.T) {
	c, _, _ := modelPause(t)
	headless := func(binary string) PauseCall {
		call := fixCall(aliasModel)
		call.Binary = binary
		return call
	}
	c.SelectModel(config.AgentCoder, ProviderClaude, aliasModel)
	p := admit(t, c, onBinary(fixCall(aliasModel), "first"), true)
	if !p.ValidFor(aliasModel) {
		t.Fatal("the early attempt was withheld")
	}
	p.Done(nil)
	admit(t, c, headless("first"), false).Release()
	admit(t, c, onBinary(fixCall(aliasModel), "second"), false).Release()
	refuse(t, c, headless("second"))

	c, _, _ = modelPause(t)
	c.SelectModel(config.AgentCoder, ProviderClaude, aliasModel)
	admit(t, c, headless("second"), true).Done(nil)
	admit(t, c, headless("third"), false).Release()
	p = admit(t, c, onBinary(fixCall(aliasModel), "first"), false)
	if !p.ValidFor(aliasModel) {
		t.Fatal("the proven model was withheld")
	}
	p.Release()
	admit(t, c, headless("second"), false).Release()
	refuse(t, c, headless("third"))
}
