package runner

import (
	"errors"
	"testing"
	"time"

	"dumb-factory/internal/config"
)

func defaultReview() PauseCall { return onBinary(reviewCall(""), "first") }

func newStaleDefault(t *testing.T) (*PauseCoordinator, *fakeClock, time.Time) {
	t.Helper()
	c, clk, _ := newTestCoordinator(t)
	p := admit(t, c, defaultReview(), false)
	if !p.ValidFor(newModel) {
		t.Fatal("the default model was not learned")
	}
	p.Done(nil)
	selectReviewer(c, oldModel)
	deadline := pauseStart.Add(time.Hour)
	admit(t, c, onBinary(reviewCall(oldModel), "first"), false).Done(quotaErr(deadline))
	return c, clk, deadline
}

func selectReviewer(c *PauseCoordinator, model string) {
	c.SelectModels(map[config.AgentRole]ModelSelection{
		config.AgentReviewer: {Provider: ProviderClaude, Model: model, Transport: "acp", Binary: "first"},
	})
}

func proveModel(t *testing.T, c *PauseCoordinator) PauseCall {
	t.Helper()
	c.SelectModel(config.AgentCoder, ProviderClaude, oldModel)
	c.SelectModel(config.AgentCoder, ProviderClaude, newModel)
	admit(t, c, fixCall(newModel), true).Done(nil)
	return fixCall(newModel)
}

func withholdUnconfirmed(t *testing.T, c *PauseCoordinator, probe bool) {
	t.Helper()
	p := admit(t, c, defaultReview(), probe)
	if p.ValidFor("") {
		t.Fatal("a session without a confirmed model was admitted")
	}
	p.Release()
	refuse(t, c, defaultReview())
}

func TestUnconfirmedSessionKeepsTheEarlyAttempt(t *testing.T) {
	c, clk, deadline := newStaleDefault(t)
	selectReviewer(c, newModel)
	selectReviewer(c, "")
	withholdUnconfirmed(t, c, true)
	if st := c.CallStatus(defaultReview()); !st.RetryAt.Equal(deadline) {
		t.Fatalf("status = %+v, want a retry at %v", st, deadline)
	}
	selectReviewer(c, newModel)
	p := admit(t, c, onBinary(reviewCall(newModel), "first"), true)
	if !p.ValidFor(newModel) {
		t.Fatal("the unused early attempt was lost")
	}
	p.Done(errors.New("exit status 1"))
	refuse(t, c, onBinary(reviewCall(newModel), "first"))
	selectReviewer(c, "")
	refuse(t, c, defaultReview())
	clk.Advance(time.Hour)
	recovery := admit(t, c, defaultReview(), true)
	if !recovery.ValidFor("") {
		t.Fatal("the ordinary recovery needs a confirmed model")
	}
	recovery.Done(nil)
	admit(t, c, defaultReview(), false).Release()
}

func TestUnconfirmedSessionDoesNotUseAProvenModel(t *testing.T) {
	c, _, _ := newStaleDefault(t)
	selectReviewer(c, "")
	coder := proveModel(t, c)
	running := admit(t, c, defaultReview(), false)
	withholdUnconfirmed(t, c, false)
	coderDefault := onBinary(fixCall(""), "first")
	for _, call := range []PauseCall{coder, coderDefault, onBinary(reviewCall(newModel), "first")} {
		p := admit(t, c, call, false)
		if !p.ValidFor(newModel) {
			t.Fatalf("%+v lost its proven model", call)
		}
		p.Release()
	}
	refuse(t, c, defaultReview())
	changes := c.Changes()
	if !running.Valid() || !running.ValidFor(newModel) {
		t.Fatal("a session with a confirmed model was withheld")
	}
	select {
	case <-changes:
	default:
		t.Fatal("the confirmation woke no waiting review")
	}
	admit(t, c, defaultReview(), false).Release()
}

func TestQuotaOfAnUnconfirmedSessionSparesTheFormerModel(t *testing.T) {
	c, clk, _ := newStaleDefault(t)
	selectReviewer(c, "")
	coder := proveModel(t, c)
	clk.Advance(time.Hour)
	recovery := admit(t, c, defaultReview(), true)
	if !recovery.ValidFor("") {
		t.Fatal("the ordinary recovery needs a confirmed model")
	}
	quota := &QuotaError{Provider: ProviderClaude, Model: oldModel, Reason: QuotaReasonUsageLimit, ResetAt: clk.Now().Add(time.Hour)}
	recovery.Done(quota)
	refuse(t, c, fixCall(oldModel))
	admit(t, c, coder, false).Release()
	withholdUnconfirmed(t, c, false)
}

func TestDefaultWithoutAModelRunsOutsideThePause(t *testing.T) {
	c, _, _ := newTestCoordinator(t)
	for i := 0; i < 2; i++ {
		p := admit(t, c, defaultReview(), false)
		if !p.ValidFor("") {
			t.Fatal("a default that reports no model was withheld")
		}
		p.Done(nil)
	}
}
