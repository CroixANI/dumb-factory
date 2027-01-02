package runner

import (
	"errors"
	"testing"
	"time"

	"dumb-factory/internal/config"
)

type knownNames struct {
	*PauseCoordinator
	t *testing.T
}

func (k knownNames) use(binary, model string) {
	k.SelectModels(map[config.AgentRole]ModelSelection{
		config.AgentCoder: {Provider: ProviderClaude, Model: model, Transport: "acp", Binary: binary},
	})
}

func (k knownNames) learn(binary, name, model string) {
	k.t.Helper()
	p := admit(k.t, k.PauseCoordinator, onBinary(fixCall(name), binary), false)
	if !p.ValidFor(model) {
		k.t.Fatalf("%s on %s does not resolve to %s", name, binary, model)
	}
	p.Done(nil)
}

func newKnownNames(t *testing.T) (knownNames, time.Time) {
	t.Helper()
	c, _, _ := newTestCoordinator(t)
	k := knownNames{c, t}
	k.learn("first", "", newModel)
	k.learn("first", newModel, newModel)
	k.learn("first", aliasModel, newModel)
	k.learn("second", newModel, newModel)
	k.learn("second", aliasModel, aliasModel)
	k.use("first", oldModel)
	deadline := pauseStart.Add(time.Hour)
	admit(t, c, reviewCall(oldModel), false).Done(quotaErr(deadline))
	return k, deadline
}

func TestNameOfTheSameModelKeepsTheUnusedAttempt(t *testing.T) {
	for name, next := range map[string]struct{ binary, model string }{
		"alias":                   {"first", newModel},
		"CLI default":             {"first", ""},
		"alias on another binary": {"second", newModel},
	} {
		for result, tc := range map[string]struct {
			end       func(*Permit)
			available bool
		}{
			"release": {(*Permit).Release, true},
			"error":   {func(p *Permit) { p.Done(errors.New("exit status 1")) }, false},
			"quota":   {func(p *Permit) { p.Done(quotaErr(time.Time{})) }, false},
			"success": {func(p *Permit) { p.Done(nil) }, true},
		} {
			for _, inFlight := range []bool{false, true} {
				t.Run(name+", "+result, func(t *testing.T) {
					k, deadline := newKnownNames(t)
					k.use("first", aliasModel)
					former, latest := onBinary(fixCall(aliasModel), "first"), onBinary(fixCall(next.model), next.binary)
					var p *Permit
					if inFlight {
						p = admit(t, k.PauseCoordinator, former, true)
					}
					k.use(next.binary, next.model)
					if !inFlight {
						refuse(t, k.PauseCoordinator, former)
						p = admit(t, k.PauseCoordinator, latest, true)
					}
					refuse(t, k.PauseCoordinator, former, latest)
					if !p.Valid() || !p.ValidFor(newModel) {
						t.Fatal("the change of the name withdrew the permit")
					}
					tc.end(p)
					if got := k.AvailableCall(latest); got != tc.available {
						t.Fatalf("available after the attempt = %t, want %t", got, tc.available)
					}
					k.use("first", aliasModel)
					if got := k.AvailableCall(former); got != tc.available {
						t.Fatalf("available under the former name = %t, want %t", got, tc.available)
					}
					if st := k.Status(ProviderClaude); !st.Paused || !st.NextAttempt.Equal(deadline) {
						t.Fatalf("pause = %+v, want it until %v", st, deadline)
					}
				})
			}
		}
	}
}

func TestDefaultModelOfHeadlessCallsDoesNotTakeAKeptAttempt(t *testing.T) {
	k, _ := newKnownNames(t)
	k.use("first", newModel)
	k.use("first", "")
	headless := fixCall("")
	headless.Binary = "first"
	refuse(t, k.PauseCoordinator, headless)
	admit(t, k.PauseCoordinator, onBinary(fixCall(""), "first"), true).Release()
}

func TestNamesOfDifferentModelsGetTheirOwnAttempts(t *testing.T) {
	k, _ := newKnownNames(t)
	for _, next := range []struct{ binary, model string }{
		{"second", newModel}, {"second", aliasModel}, {"first", newModel}, {"second", aliasModel},
	} {
		k.use(next.binary, next.model)
		call := onBinary(fixCall(next.model), next.binary)
		admit(t, k.PauseCoordinator, call, true).Done(errors.New("exit status 1"))
		refuse(t, k.PauseCoordinator, call)
	}
	k.use("first", aliasModel)
	refuse(t, k.PauseCoordinator, onBinary(fixCall(aliasModel), "first"))
}
