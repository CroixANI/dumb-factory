package store

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const ownerURL = "https://github.com/owner/repo/pull/59"

func stoppedPR() OwnerPR {
	return OwnerPR{Number: 59, URL: ownerURL, Title: "Add search", IssueNumber: 12, Status: OwnerPRHumanReview, HoldLabels: []string{"automation-stopped"}}
}

func drainedPR() OwnerPR {
	return OwnerPR{Number: 60, URL: "https://github.com/owner/repo/pull/60", IssueNumber: 13, Status: OwnerPRResume, Reason: "the review has not started", Resumable: true, CheckedAt: &t0}
}

func ownerNumbers(o *OwnerPRs) []int {
	numbers := []int{}
	if o != nil {
		for _, pr := range o.PRs {
			numbers = append(numbers, pr.Number)
		}
	}
	return numbers
}

func waitOwnerPRs(t *testing.T, w *Writer, at time.Time) *Snapshot {
	t.Helper()
	return waitFor(t, w, "owner PR read", func(s *Snapshot) bool {
		return s.OwnerPRs != nil && (s.OwnerPRs.ObservedAt != nil && s.OwnerPRs.ObservedAt.Equal(at) || s.OwnerPRs.FailedAt != nil && s.OwnerPRs.FailedAt.Equal(at))
	})
}

func TestOwnerPRsSurviveFailedReadsAndRestart(t *testing.T) {
	st, _ := openTest(t)
	open := func() *Writer {
		w, err := NewWriter(st, Recovery{}, WriterOptions{Repository: "croixani/dumb-factory", Slots: 1})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	w := open()
	if w.Snapshot().OwnerPRs != nil {
		t.Fatal("a factory without a read must not claim an empty list")
	}
	w.RecordOwnerPRs(t0, []OwnerPR{drainedPR(), stoppedPR()})
	w.RecordOwnerPRsFailure(t0.Add(time.Minute))
	snap := waitOwnerPRs(t, w, t0.Add(time.Minute))
	if got := ownerNumbers(snap.OwnerPRs); !reflect.DeepEqual(got, []int{59, 60}) || !snap.OwnerPRs.ObservedAt.Equal(t0) {
		t.Fatalf("after a failed read = %+v, want the last list with its read time", snap.OwnerPRs)
	}
	closeWriter(t, w)

	w = open()
	restored := w.Snapshot().OwnerPRs
	if got := ownerNumbers(restored); !reflect.DeepEqual(got, []int{59, 60}) || !restored.ObservedAt.Equal(t0) || restored.FailedAt == nil {
		t.Fatalf("after a restart = %+v, want the stored list marked as old", restored)
	}
	w.RecordOwnerPRs(t0.Add(2*time.Minute), []OwnerPR{drainedPR()})
	w.RecordOwnerPRs(t0.Add(time.Second), []OwnerPR{stoppedPR()})
	snap = waitOwnerPRs(t, w, t0.Add(2*time.Minute))
	if got := ownerNumbers(snap.OwnerPRs); !reflect.DeepEqual(got, []int{60}) || snap.OwnerPRs.FailedAt != nil {
		t.Fatalf("after a fresh read = %+v, want only the PR that GitHub still lists", snap.OwnerPRs)
	}
	closeWriter(t, w)
	state, err := st.ReadState()
	if err != nil || !reflect.DeepEqual(ownerNumbers(state.OwnerPRs), []int{60}) {
		t.Errorf("state.json = %+v, %v; an older read must not replace a newer one", state.OwnerPRs, err)
	}
}

func TestStateWithoutOwnerPRsStaysReadable(t *testing.T) {
	old, err := DecodeState([]byte(`{"schema_version":1,"repository":"o/r","status":"running","slots":1}`))
	if err != nil || old.OwnerPRs != nil || old.OwnerPRs.Includes(ownerURL) || ownerNumbers(projectOwnerPRs(old.OwnerPRs, nil, t0)) == nil {
		t.Errorf("old state = %+v, %v", old, err)
	}
	data, err := json.Marshal(buildState(FactoryState{Slots: 1}, &Snapshot{}, nil))
	if err != nil || strings.Contains(string(data), "owner_prs") {
		t.Errorf("state without a read = %s, %v; want no owner_prs", data, err)
	}
	type oldState struct {
		SchemaVersion int           `json:"schema_version"`
		Status        ProcessStatus `json:"status"`
	}
	data, err = json.Marshal(buildState(FactoryState{Status: ProcessRunning}, &Snapshot{OwnerPRs: &OwnerPRs{ObservedAt: &t0, PRs: []OwnerPR{stoppedPR()}}}, nil))
	var reader oldState
	if err != nil || json.Unmarshal(data, &reader) != nil || reader.SchemaVersion != StateSchemaVersion || reader.Status != ProcessRunning {
		t.Errorf("old reader got %+v from %s", reader, data)
	}
}

func TestOwnerPRProjection(t *testing.T) {
	before, after := t0.Add(-time.Minute), t0.Add(time.Minute)
	run := func(change func(*RunSummary)) RunSummary {
		r := RunSummary{RunID: "a", PRURL: ownerURL + "/", Status: StatusEscalated, StartedAt: before.Add(-time.Hour), FinishedAt: &before}
		change(&r)
		return r
	}
	released := func(at time.Time) func(*RunSummary) {
		return func(r *RunSummary) {
			r.Status, r.FinishedAt, r.SlotTransitions = StatusRunning, nil, []SlotTransition{{Time: at}}
		}
	}
	held, drained := stoppedPR(), drainedPR()
	drained.URL = ownerURL
	recorded := held
	recorded.Reason = "reviewer failed"
	recorded.Resumable, recorded.CheckedAt, recorded.Evidence = true, &t0, "checked"
	working := func(kind string, started time.Time, stages ...StageTransition) RunSummary {
		return run(func(r *RunSummary) {
			r.Kind, r.Status, r.FinishedAt, r.Slot, r.StartedAt, r.StageTransitions = kind, StatusRunning, nil, 1, started, stages
		})
	}
	waits := func(at time.Time) StageTransition { return StageTransition{Time: at, Stage: StageWaitingMerge} }
	for _, tc := range []struct {
		name   string
		pr     OwnerPR
		runs   []RunSummary
		hidden bool
		reason string
		busy   bool
	}{
		{name: "no run", pr: held},
		{name: "recorded reason", pr: recorded, reason: "reviewer failed"},
		{name: "held in a busy slot", pr: recorded, runs: []RunSummary{working(KindIssue, before)}, reason: "reviewer failed", busy: true},
		{name: "label read before the work in the slot", pr: held, runs: []RunSummary{working(KindIssue, after)}, hidden: true},
		{name: "resume in progress", pr: held, runs: []RunSummary{working(KindResume, before)}, hidden: true},
		{name: "held in the merge wait of a resume", pr: recorded, runs: []RunSummary{working(KindResume, before.Add(-time.Hour), waits(before))}, reason: "reviewer failed", busy: true},
		{name: "label read before the merge wait of a resume", pr: held, runs: []RunSummary{working(KindResume, before, waits(after))}, hidden: true},
		{name: "drained PR in a busy slot", pr: drained, runs: []RunSummary{working(KindIssue, before)}, hidden: true},
		{name: "work outside slots", pr: drained, runs: []RunSummary{run(func(r *RunSummary) { r.Status, r.FinishedAt = StatusRunning, nil })}, hidden: true},
		{name: "held while waiting for merge", pr: held, runs: []RunSummary{run(released(before))}},
		{name: "label read before the merge wait", pr: held, runs: []RunSummary{run(released(after))}, hidden: true},
		{name: "ready after a drain", pr: drained, runs: []RunSummary{run(released(before))}, hidden: true},
		{name: "resume succeeded after the read", pr: held, runs: []RunSummary{run(func(r *RunSummary) { r.Status, r.FinishedAt = StatusSucceeded, &after })}, hidden: true},
		{name: "succeeded before the read", pr: held, runs: []RunSummary{run(func(r *RunSummary) { r.Status = StatusSucceeded })}},
		{name: "resume failed after the read", pr: held, runs: []RunSummary{run(func(r *RunSummary) { r.Status, r.FinishedAt = StatusFailed, &after })}},
		{name: "merged", pr: held, runs: []RunSummary{run(func(r *RunSummary) {
			r.Delivery = &DeliveryEvidence{Kind: DeliveryMerged, At: before, PRURL: ownerURL}
		})}, hidden: true},
		{name: "closed after the read", pr: held, runs: []RunSummary{run(func(r *RunSummary) {
			r.PRClosure = &DeliveryEvidence{Kind: DeliveryClosed, At: after, PRURL: ownerURL}
		})}, hidden: true},
		{name: "reopened before the read", pr: held, runs: []RunSummary{run(func(r *RunSummary) {
			r.PRClosure = &DeliveryEvidence{Kind: DeliveryClosed, At: before, PRURL: ownerURL}
		})}},
		{name: "another PR", pr: held, runs: []RunSummary{run(func(r *RunSummary) { r.PRURL, r.Status = ownerURL+"0", StatusRunning })}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs := map[string]*runState{}
			for _, r := range tc.runs {
				runs[r.RunID] = &runState{sum: r}
			}
			observed := &OwnerPRs{ObservedAt: &t0, PRs: []OwnerPR{tc.pr}}
			got := projectOwnerPRs(observed, runs, t0)
			if (len(got.PRs) == 0) != tc.hidden {
				t.Fatalf("entries = %+v, want hidden = %v", got.PRs, tc.hidden)
			}
			if !tc.hidden && tc.pr.Status == OwnerPRHumanReview && got.PRs[0].Reason != tc.reason {
				t.Errorf("reason = %q, want %q", got.PRs[0].Reason, tc.reason)
			}
			if !tc.hidden && (got.PRs[0].Resumable != (tc.pr.Resumable && !tc.busy) || tc.busy && got.PRs[0].Evidence != "") {
				t.Errorf("resume hint = %+v in a busy slot = %v", got.PRs[0], tc.busy)
			}
			if !reflect.DeepEqual(observed.PRs[0], tc.pr) {
				t.Error("the projection changed the observed list")
			}
		})
	}
}

func TestResumeCommandExpiresWithoutANewCheck(t *testing.T) {
	held := stoppedPR()
	held.Resumable, held.CheckedAt, held.Reason, held.Evidence = true, &t0, "reviewer failed", "checked"
	fresh := func(o *OwnerPRs, want bool) bool {
		return o != nil && len(o.PRs) == 2 && !slices.ContainsFunc(o.PRs, func(pr OwnerPR) bool {
			return pr.Resumable != want || (pr.CheckedAt != nil) != want || (pr.Status == OwnerPRResume) != (want && !pr.Held()) || pr.Reason == ""
		})
	}
	t.Run("heartbeat", func(t *testing.T) {
		h := newHeartbeatWriter(t, 1)
		h.w.RecordOwnerPRs(t0, []OwnerPR{held, drainedPR()})
		waitFor(t, h.w, "proven commands", func(s *Snapshot) bool { return fresh(s.OwnerPRs, true) })
		h.clock.Advance(ResumeProofMaxAge - time.Second)
		h.ticker.c <- h.clock.Now()
		h.ticker.c <- h.clock.Now()
		if snap := h.w.Snapshot(); !fresh(snap.OwnerPRs, true) {
			t.Fatalf("commands ended early: %+v", snap.OwnerPRs)
		}
		h.clock.Advance(time.Second)
		h.ticker.c <- h.clock.Now()
		h.ticker.c <- h.clock.Now()
		snap, states := h.w.Snapshot(), h.states()
		if !fresh(snap.OwnerPRs, false) || !fresh(states[len(states)-1].OwnerPRs, false) || !fresh(h.lastSnapshot().OwnerPRs, false) {
			t.Errorf("old commands stay: %+v", snap.OwnerPRs)
		}
		if snap.OwnerPRs.PRs[0].Evidence != "checked" || !snap.UpdatedAt.Equal(h.clock.Now()) {
			t.Errorf("the reason lost its evidence or the change its time: %+v at %s", snap.OwnerPRs.PRs[0], snap.UpdatedAt)
		}
	})
	t.Run("restart", func(t *testing.T) {
		st, _ := openTest(t)
		now := t0
		open := func() *Writer {
			w, err := NewWriter(st, Recovery{}, WriterOptions{Repository: "croixani/dumb-factory", Slots: 1, Now: func() time.Time { return now }})
			if err != nil {
				t.Fatal(err)
			}
			return w
		}
		w := open()
		w.RecordOwnerPRs(t0, []OwnerPR{held, drainedPR()})
		closeWriter(t, w)
		for _, step := range []struct {
			at   time.Duration
			want bool
		}{{ResumeProofMaxAge - time.Second, true}, {ResumeProofMaxAge, false}} {
			now = t0.Add(step.at)
			w = open()
			if got := w.Snapshot().OwnerPRs; !fresh(got, step.want) {
				t.Errorf("%s after the check = %+v, want commands %v", step.at, got, step.want)
			}
			closeWriter(t, w)
		}
	})
}

func TestSnapshotKnowsWorkOnAPR(t *testing.T) {
	run := []RunSummary{{PRURL: ownerURL + "/"}}
	for name, snap := range map[string]*Snapshot{"slot": {Active: run}, "merge wait": {Waiting: run}} {
		if !snap.Working(ownerURL) || snap.Working(ownerURL+"0") {
			t.Errorf("%s: the run on the PR is not recognized", name)
		}
	}
	if (&Snapshot{Recent: run}).Working(ownerURL) {
		t.Error("a finished run counts as work")
	}
}

func TestHeldPRReplacesItsMergeWait(t *testing.T) {
	h := newHeartbeatWriter(t, 1)
	r, err := h.w.Begin(RunSummary{Kind: KindIssue, IssueNumber: 12, Slot: 1, Stage: StageWaitingMerge, PRURL: ownerURL})
	if err != nil {
		t.Fatal(err)
	}
	h.w.RecordOwnerPRs(h.clock.Advance(time.Second), []OwnerPR{stoppedPR()})
	if snap := waitOwnerPRs(t, h.w, h.clock.Now()); len(snap.OwnerPRs.PRs) != 1 || len(snap.Active) != 1 || len(ProjectWaiting(snap)) != 0 {
		t.Fatalf("a hold during the merge wait in a slot is lost: %+v", snap.OwnerPRs)
	}
	r.SlotTransitions = []SlotTransition{{Time: h.clock.Advance(time.Second)}}
	h.w.Update(r, nil)
	waitFor(t, h.w, "merge wait", func(s *Snapshot) bool { return len(ProjectWaiting(s)) == 1 && len(s.OwnerPRs.PRs) == 0 })
	h.w.RecordOwnerPRs(h.clock.Advance(time.Second), []OwnerPR{stoppedPR()})
	snap := waitOwnerPRs(t, h.w, h.clock.Now())
	if len(snap.OwnerPRs.PRs) != 1 || len(ProjectWaiting(snap)) != 0 {
		t.Errorf("held PR = %+v and merge waits = %+v, want one card", snap.OwnerPRs.PRs, ProjectWaiting(snap))
	}
	h.w.RecordOwnerPRs(h.clock.Advance(time.Second), nil)
	snap = waitOwnerPRs(t, h.w, h.clock.Now())
	if len(snap.OwnerPRs.PRs) != 0 || len(ProjectWaiting(snap)) != 1 {
		t.Errorf("after the label was removed: %+v and %+v", snap.OwnerPRs.PRs, ProjectWaiting(snap))
	}
}

func TestOwnerPRTextIsBounded(t *testing.T) {
	h := newHeartbeatWriter(t, 1)
	pr := stoppedPR()
	pr.Title, pr.Reason = strings.Repeat("é", MaxIssueTitleBytes), strings.Repeat("é", MaxOwnerPRReasonBytes)
	h.w.RecordOwnerPRs(t0, []OwnerPR{pr})
	got := waitOwnerPRs(t, h.w, t0).OwnerPRs.PRs[0]
	if len(got.Title) > MaxIssueTitleBytes || len(got.Reason) > MaxOwnerPRReasonBytes {
		t.Errorf("title %d bytes, reason %d bytes", len(got.Title), len(got.Reason))
	}
}

func TestOwnerPRApprovalIsAPublishedChange(t *testing.T) {
	plain, approved := drainedPR(), drainedPR()
	approved.Approved = true
	if sameOwnerPRs(&OwnerPRs{PRs: []OwnerPR{plain}}, &OwnerPRs{PRs: []OwnerPR{approved}}) {
		t.Error("a new approval does not change the published list")
	}
}
