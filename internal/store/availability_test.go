package store

import (
	"context"
	"reflect"
	"testing"
	"time"

	"dumb-factory/internal/runner"
)

func TestPauseReasonCodesAreBounded(t *testing.T) {
	cases := map[string]string{
		runner.QuotaReasonUsageLimit: PauseReasonQuota,
		" Quota ":                    PauseReasonQuota,
		"rate_limit":                 PauseReasonRateLimit,
		"too_many_requests":          PauseReasonRateLimit,
		"authentication":             PauseReasonAuthentication,
		"unauthorized":               PauseReasonAuthentication,
		"":                           PauseReasonUnknown,
		"the provider said no":       PauseReasonUnknown,
	}
	for reason, want := range cases {
		if got := PauseReasonCode(reason); got != want {
			t.Errorf("PauseReasonCode(%q) = %q, want %q", reason, got, want)
		}
	}
}

func availabilityOf(t *testing.T, list []ProviderAvailability, provider string) ProviderAvailability {
	t.Helper()
	for _, a := range list {
		if a.Provider == provider {
			return a
		}
	}
	t.Fatalf("provider %q missing from %+v", provider, list)
	return ProviderAvailability{}
}

type availabilityHarness struct {
	w     *Writer
	be    *fakeBackend
	clock *fakeClock
	tick  *fakeTicker
}

func newAvailabilityWriter(t *testing.T, providers []string) *availabilityHarness {
	t.Helper()
	h := &availabilityHarness{be: newFakeBackend(), clock: &fakeClock{now: t0}, tick: &fakeTicker{c: make(chan time.Time)}}
	h.w, _ = newFakeWriter(t, h.be, WriterOptions{
		Now:        h.clock.Now,
		Repository: "owner/repo",
		Slots:      3,
		Providers:  providers,
		NewTicker:  func(time.Duration) Ticker { return h.tick },
	})
	return h
}

func (h *availabilityHarness) begin(t *testing.T, issue, slot int) RunSummary {
	t.Helper()
	r, err := h.w.Begin(RunSummary{Kind: KindIssue, BlueprintID: BlueprintIssue, IssueNumber: issue, Slot: slot, Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	snap := waitFor(t, h.w, "run with a cycle", func(s *Snapshot) bool {
		for _, a := range s.Active {
			if a.RunID == r.RunID && a.CycleID != "" {
				return true
			}
		}
		return false
	})
	for _, a := range snap.Active {
		if a.RunID == r.RunID {
			return a
		}
	}
	return r
}

func TestSnapshotDistinguishesPausedAvailableAndUnknownProviders(t *testing.T) {
	h := newAvailabilityWriter(t, []string{"claude", "codex", "antigravity"})
	paused := h.begin(t, 7, 2)
	other := h.begin(t, 8, 3)

	at := h.clock.Advance(time.Minute)
	done := at
	other.Steps = []Step{{Role: "coding", Provider: "codex", Slot: 3, StartedAt: &t0, FinishedAt: &done, Status: "success"}}
	if !h.w.Update(other, nil) {
		t.Fatal("update dropped")
	}
	next, reset := at.Add(time.Hour), at.Add(2*time.Hour)
	h.w.RecordProvider(ProviderEvent{
		Time: at, Kind: runner.PauseEventPaused, Provider: "claude", Role: "coder", Reason: runner.QuotaReasonUsageLimit,
		NextAttempt: &next, ResetAt: &reset, Slots: []int{2}, Runs: []string{paused.RunID},
	})
	snap := waitFor(t, h.w, "claude pause", func(s *Snapshot) bool {
		return availabilityOf(t, s.Availability, "claude").Status == ProviderPaused &&
			availabilityOf(t, s.Availability, "codex").Status == ProviderAvailable
	})

	claude := availabilityOf(t, snap.Availability, "claude")
	if claude.ReasonCode != PauseReasonQuota || claude.Reason != runner.QuotaReasonUsageLimit {
		t.Errorf("claude reason = %q/%q, want the raw reason and the quota code", claude.Reason, claude.ReasonCode)
	}
	if !reflect.DeepEqual(claude.Slots, []int{2}) || !reflect.DeepEqual(claude.Cycles, []string{paused.CycleID}) {
		t.Errorf("claude waiting work = %v / %v, want slot 2 and cycle %s", claude.Slots, claude.Cycles, paused.CycleID)
	}
	if claude.NextAttempt == nil || !claude.NextAttempt.Equal(next) || claude.ResetAt == nil || !claude.ResetAt.Equal(reset) {
		t.Errorf("claude times = %+v, want next attempt and reset", claude)
	}
	codex := availabilityOf(t, snap.Availability, "codex")
	if codex.ObservedAt == nil || !codex.ObservedAt.Equal(done) || codex.ReasonCode != "" || len(codex.Slots) != 0 {
		t.Errorf("codex = %+v, want available from the finished step", codex)
	}
	if ag := availabilityOf(t, snap.Availability, "antigravity"); ag.Status != ProviderUnknown || ag.ObservedAt != nil || ag.Slots == nil || ag.Cycles == nil {
		t.Errorf("antigravity = %+v, want unknown with empty lists", ag)
	}
	if snap.Aggregates.Runs.Failed != 0 || snap.Tasks.Counts.Failed != 0 || len(snap.Active) != 2 {
		t.Errorf("a pause changed task outcomes: runs %+v, tasks %+v, active %d", snap.Aggregates.Runs, snap.Tasks.Counts, len(snap.Active))
	}

	st := waitStateWith(t, h.be, func(st FactoryState) bool {
		return len(st.Providers) == 3 && st.Providers[1].Provider == "claude" && st.Providers[1].Status == ProviderPaused
	})
	for _, s := range st.SlotActivity {
		want := ""
		if s.Slot == 2 {
			want = "claude"
		}
		if s.PausedBy != want {
			t.Errorf("slot %d paused by %q, want %q", s.Slot, s.PausedBy, want)
		}
	}
}

func waitStateWith(t *testing.T, be *fakeBackend, cond func(FactoryState) bool) FactoryState {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		be.mu.Lock()
		states := append([]FactoryState(nil), be.states...)
		be.mu.Unlock()
		if n := len(states); n > 0 && cond(states[n-1]) {
			return states[n-1]
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for state; have %+v", states)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestUnknownProvidersNeedCurrentEvidence(t *testing.T) {
	since := t0.Add(time.Hour)
	before, after := t0, since.Add(time.Minute)
	w, _ := newFakeWriter(t, newFakeBackend(), WriterOptions{
		Now:       func() time.Time { return since },
		Providers: []string{"claude", " codex ", "antigravity", ""},
		ProviderHistory: []ProviderEvent{
			{Time: before, Kind: runner.PauseEventPaused, Provider: "claude", Reason: runner.QuotaReasonUsageLimit},
			{Time: after, Kind: runner.PauseEventPaused, Provider: "antigravity"},
		},
	})
	if !w.RecordProvider(ProviderEvent{Time: since, Kind: "something_new", Provider: "codex"}) {
		t.Fatal("provider event was refused")
	}
	closeWriter(t, w)
	confirmed := map[string]time.Time{}
	r := RunSummary{Steps: []Step{
		{Provider: "antigravity", FinishedAt: &after, Status: StepStatusError},
		{Provider: "antigravity", FinishedAt: &after, Status: StepStatusQuota},
		{Provider: "antigravity", FinishedAt: &after, Status: StepStatusInterrupted},
		{Provider: "antigravity", Status: "success"},
		{Provider: "claude", FinishedAt: &before, Status: "success"},
		{Provider: "codex", WorkerID: WorkerHost, FinishedAt: &after, Status: "success"},
	}}
	recordConfirmations(confirmed, &r, since)
	if len(confirmed) != 0 {
		t.Fatalf("confirmed = %v, want no evidence from failures, open steps, host steps or a previous process", confirmed)
	}
	got := w.Snapshot().Availability
	if len(got) != 3 {
		t.Fatalf("availability = %+v, want the three configured providers", got)
	}
	for _, a := range got {
		if a.Status != ProviderUnknown || a.ObservedAt != nil || a.ReasonCode != "" {
			t.Errorf("%s = %+v, want unknown without a stale pause", a.Provider, a)
		}
	}
	if got := buildAvailability(nil, nil, nil, nil); got == nil || len(got) != 0 {
		t.Errorf("no providers = %#v, want an empty list", got)
	}
}

func TestRecordProviderIgnoresLateProbeAfterRecovery(t *testing.T) {
	for mode, continuous := range map[string]bool{"continuous": true, "once": false} {
		t.Run(mode, func(t *testing.T) {
			clock := &fakeClock{now: t0}
			w, _ := newFakeWriter(t, newFakeBackend(), WriterOptions{Continuous: continuous, Now: clock.Now})
			recovered := clock.Advance(2 * time.Second)
			for _, event := range []ProviderEvent{
				{Time: t0, Kind: runner.PauseEventPaused, Provider: "codex"},
				{Time: recovered, Kind: runner.PauseEventRecovered, Provider: "codex"},
				{Time: t0.Add(time.Second), Kind: runner.PauseEventProbe, Provider: "codex"},
			} {
				if !w.RecordProvider(event) {
					t.Fatalf("provider event %q was refused", event.Kind)
				}
			}
			closeWriter(t, w)
			got := availabilityOf(t, w.Snapshot().Availability, "codex")
			if got.Status != ProviderAvailable || got.ObservedAt == nil || !got.ObservedAt.Equal(recovered) {
				t.Errorf("availability = %+v, want available at %v", got, recovered)
			}
		})
	}
}

func TestAvailabilityFollowsLatestTransition(t *testing.T) {
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	active := []RunSummary{
		{RunID: "r-1", CycleID: "c-1", Status: StatusRunning, Slot: 1},
		{RunID: "r-2", CycleID: "c-2", Status: StatusRunning, Slot: 2},
	}
	events := []ProviderEvent{
		{Time: at(1), Kind: runner.PauseEventPaused, Provider: "claude", Reason: "rate_limit", Slots: []int{1, 2}},
		{Time: at(2), Kind: runner.PauseEventProbe, Provider: "claude", Reason: "rate_limit", Slots: []int{1, 4}},
		{Time: at(1), Kind: runner.PauseEventPaused, Provider: "codex", Reason: "authentication", Runs: []string{"r-2", "gone"}},
		{Time: at(3), Kind: runner.PauseEventRecovered, Provider: "codex"},
		{Time: at(2), Kind: runner.PauseEventProbe, Provider: "codex"},
		{Time: at(1), Kind: runner.PauseEventPaused, Provider: "agy", Runs: []string{"r-2"}, Slots: []int{1}},
	}
	confirmed := map[string]time.Time{"claude": at(5), "codex": at(4)}
	latest := providerTransitions{}
	for _, e := range events {
		latest.record(e, at(5))
	}
	got := buildAvailability([]string{"claude", "codex"}, latest, confirmed, active)

	claude := availabilityOf(t, got, "claude")
	if claude.Status != ProviderProbing || claude.ReasonCode != PauseReasonRateLimit || !reflect.DeepEqual(claude.Slots, []int{1}) || !reflect.DeepEqual(claude.Cycles, []string{"c-1"}) {
		t.Errorf("claude = %+v, want a rate-limit probe affecting only the active slot 1", claude)
	}
	codex := availabilityOf(t, got, "codex")
	if codex.Status != ProviderAvailable || codex.ObservedAt == nil || !codex.ObservedAt.Equal(at(4)) || codex.ReasonCode != "" {
		t.Errorf("codex = %+v, want available at the latest confirmation", codex)
	}
	agy := availabilityOf(t, got, "agy")
	if agy.Status != ProviderPaused || agy.ReasonCode != PauseReasonUnknown || !reflect.DeepEqual(agy.Slots, []int{2}) || !reflect.DeepEqual(agy.Cycles, []string{"c-2"}) {
		t.Errorf("agy = %+v, want an unknown-cause pause resolved by run, not by slot", agy)
	}
}

func TestUnchangedPublishKeepsLastDataChange(t *testing.T) {
	h := newAvailabilityWriter(t, nil)
	r := h.begin(t, 5, 1)
	first := h.w.Snapshot()
	if first.UpdatedAt.IsZero() {
		t.Fatal("snapshot has no last data change")
	}

	h.clock.Advance(time.Minute)
	h.w.Progress("unknown-run", "ignored", 1)
	second := waitFor(t, h.w, "republished snapshot", func(s *Snapshot) bool { return s.GeneratedAt.After(first.GeneratedAt) })
	if !second.UpdatedAt.Equal(first.UpdatedAt) {
		t.Errorf("a no-op publish moved the last data change from %v to %v", first.UpdatedAt, second.UpdatedAt)
	}

	checked := h.clock.Advance(time.Minute)
	obs := ReleaseObservation{Repository: "owner/repo", ObservedAt: checked, Coverage: ReleaseCoverage{
		Releases: SourceCoverage{State: "complete", CheckedAt: &checked, CompleteAt: &checked},
	}}
	h.w.RecordReleases(obs)
	third := waitFor(t, h.w, "first release observation", func(s *Snapshot) bool { return s.Releases != nil })
	again := h.clock.Advance(time.Minute)
	obs.ObservedAt = again
	obs.Coverage.Releases.CheckedAt, obs.Coverage.Releases.CompleteAt = &again, &again
	h.w.RecordReleases(obs)
	fourth := waitFor(t, h.w, "repeated release observation", func(s *Snapshot) bool {
		return s.Releases != nil && s.GeneratedAt.After(third.GeneratedAt)
	})
	if !fourth.UpdatedAt.Equal(third.UpdatedAt) {
		t.Errorf("an unchanged release poll moved the last data change from %v to %v", third.UpdatedAt, fourth.UpdatedAt)
	}

	beat := h.clock.Advance(time.Minute)
	h.tick.tick(t, beat)
	st := waitStateWith(t, h.be, func(st FactoryState) bool { return st.HeartbeatAt.Equal(beat) })
	if st.UpdatedAt == nil || !st.UpdatedAt.Equal(fourth.UpdatedAt) {
		t.Errorf("heartbeat state updated_at = %v, want the unchanged %v", st.UpdatedAt, fourth.UpdatedAt)
	}

	changed := h.clock.Advance(time.Minute)
	h.w.Progress(r.RunID, "working", 2)
	fifth := waitFor(t, h.w, "progress", func(s *Snapshot) bool { return len(s.Active) == 1 && s.Active[0].ProgressNote == "working" })
	if !fifth.UpdatedAt.After(fourth.UpdatedAt) || fifth.UpdatedAt.Before(changed) {
		t.Errorf("progress last data change = %v, want it to advance past %v", fifth.UpdatedAt, fourth.UpdatedAt)
	}
	if err := h.w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}
