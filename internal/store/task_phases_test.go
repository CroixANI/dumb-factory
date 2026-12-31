package store

import (
	"math/rand"
	"reflect"
	"testing"
	"time"
)

func phaseTime(minutes int) time.Time {
	return time.Date(2026, 12, 1, 20, minutes, 0, 0, time.UTC)
}

func phaseRun(start int, events ...PhaseEvent) *RunSummary {
	return &RunSummary{PRURL: cyclePR1, StartedAt: phaseTime(start), Phases: &RunPhases{Events: events}}
}

func phaseEvent(minute int, kind, head string) PhaseEvent {
	return PhaseEvent{Kind: kind, HeadSHA: head, Time: phaseTime(minute)}
}

func phaseCI(minute int, head, result string) CIObservation {
	return CIObservation{Time: phaseTime(minute), HeadSHA: head, Conclusion: result}
}

func phaseStep(stage string, start, end int) Step {
	return Step{StageID: stage, StartedAt: ptr(phaseTime(start)), FinishedAt: ptr(phaseTime(end))}
}

func phasePause(start, end int) LimitPause {
	return LimitPause{Start: phaseTime(start), End: ptr(phaseTime(end)), Provider: "claude"}
}

func mergedPhases(end int, head string, runs ...*RunSummary) *TaskPhases {
	return taskPhases(&CycleOutcome{StartedAt: phaseTime(0), EffectiveAt: phaseTime(end), PRURL: cyclePR1, Reason: DeliveryMerged, mergedHead: head}, runs)
}

func mergeWait(start, end int, final bool) HumanWait {
	return HumanWait{Reason: WaitMerge, Final: final, Start: phaseTime(start), End: phaseTime(end)}
}

func unknownWait(reason string, start, end int) UnknownWait {
	return UnknownWait{Reason: reason, Start: ptr(phaseTime(start)), End: ptr(phaseTime(end))}
}

func checkPhases(t *testing.T, got *TaskPhases, want TaskPhases) {
	t.Helper()
	if !reflect.DeepEqual(got, &want) {
		t.Fatalf("phases = %+v, split = %+v, want %+v, split = %+v", got, got.FinalWait, want, want.FinalWait)
	}
}

func TestTaskPhasesReady(t *testing.T) {
	const minute = time.Minute
	ready := phaseEvent(0, ReadyConfirmed, "a")
	t.Run("overnight without owner", func(t *testing.T) {
		r := phaseRun(0, ready)
		r.CIObservations = []CIObservation{phaseCI(4, "a", CIPassed)}
		checkPhases(t, mergedPhases(484, "A", r), TaskPhases{AfterReady: 484 * minute,
			FinalWait: &ReadySplit{CI: 4 * minute, Merge: 8 * time.Hour}, HumanWaits: []HumanWait{mergeWait(4, 484, true)}})
	})
	t.Run("conflict with two passes", func(t *testing.T) {
		r := phaseRun(0, ready, phaseEvent(720, RepairConflict, "a"), phaseEvent(760, ReadyConfirmed, "b"))
		r.Steps = []Step{phaseStep(StageIDConflictRepair, 720, 760)}
		r.CIObservations = []CIObservation{phaseCI(5, "a", CIPassed), phaseCI(765, "b", CIPassed), phaseCI(770, "b", CIPassed)}
		checkPhases(t, mergedPhases(780, "b", r), TaskPhases{AfterReady: 740 * minute, ConflictRepair: 40 * minute,
			FinalWait: &ReadySplit{CI: 5 * minute, Merge: 15 * minute}, HumanWaits: []HumanWait{mergeWait(5, 720, false), mergeWait(765, 780, true)}})
		r.Phases.Events[2].HeadSHA = "a"
		r.CIObservations = r.CIObservations[:1]
		checkPhases(t, mergedPhases(780, "a", r), TaskPhases{AfterReady: 740 * minute, ConflictRepair: 40 * minute,
			FinalWait: &ReadySplit{Merge: 20 * minute}, HumanWaits: []HumanWait{mergeWait(5, 720, false), mergeWait(760, 780, true)}})
		r.CIObservations = append(r.CIObservations, phaseCI(750, "a", CIPending))
		if got := mergedPhases(780, "a", r); got.FinalWait != nil || !reflect.DeepEqual(got.UnknownWaits, []UnknownWait{unknownWait(WaitAfterReady, 760, 780)}) {
			t.Fatalf("pass superseded by pending = %+v", got)
		}
	})
	t.Run("branch update before CI passes", func(t *testing.T) {
		for _, result := range []string{CIPending, CIFailed} {
			r := phaseRun(0, ready, phaseEvent(10, ReadyConfirmed, "b"))
			r.CIObservations = []CIObservation{phaseCI(2, "a", result), phaseCI(15, "b", CIPassed)}
			checkPhases(t, mergedPhases(75, "b", r), TaskPhases{AfterReady: 75 * minute,
				FinalWait: &ReadySplit{CI: 5 * minute, Merge: 60 * minute}, HumanWaits: []HumanWait{mergeWait(15, 75, true)}})
		}
	})
	t.Run("failed CI then fix", func(t *testing.T) {
		r := phaseRun(0, ready, phaseEvent(10, RepairCI, "a"), phaseEvent(30, ReadyConfirmed, "b"))
		r.Steps = []Step{phaseStep(fixStageID, 10, 30)}
		r.CIObservations = []CIObservation{phaseCI(10, "a", CIFailed), phaseCI(35, "b", CIPassed)}
		checkPhases(t, mergedPhases(95, "b", r), TaskPhases{AfterReady: 75 * minute, Fix: 20 * minute,
			FinalWait: &ReadySplit{CI: 5 * minute, Merge: 60 * minute}, HumanWaits: []HumanWait{mergeWait(35, 95, true)}})
	})
	t.Run("work and pauses cut waits", func(t *testing.T) {
		r := phaseRun(0, ready)
		r.CIObservations = []CIObservation{phaseCI(10, "a", CIPassed)}
		r.Steps = []Step{phaseStep(reviewStageID, 5, 15), phaseStep(implementationStageID, 30, 40), phaseStep(StageIDMergeWait, 0, 60)}
		r.Phases.LimitPauses = []LimitPause{phasePause(20, 25), phasePause(35, 45)}
		checkPhases(t, mergedPhases(60, "a", r), TaskPhases{Coding: 10 * minute, Review: 10 * minute, LimitPause: 10 * minute, AfterReady: 30 * minute,
			FinalWait: &ReadySplit{CI: 5 * minute, Merge: 25 * minute}, HumanWaits: []HumanWait{mergeWait(15, 20, true), mergeWait(25, 30, true), mergeWait(45, 60, true)}})
	})
}

func TestTaskPhasesUnconfirmedCI(t *testing.T) {
	for _, test := range []struct {
		name   string
		result string
		repair string
		zero   bool
	}{
		{"failed CI", CIFailed, RepairCI, true},
		{"conflict while pending", CIPending, RepairConflict, true},
		{"pending before CI retry", CIPending, RepairCI, false},
		{"no CI", "", RepairConflict, false},
		{"cancelled without repair", CIPending, "", false},
		{"action_required without repair", CIPending, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := phaseRun(0, phaseEvent(0, ReadyConfirmed, "a"))
			bound := 0
			if test.result != "" {
				r.CIObservations = []CIObservation{phaseCI(2, "a", test.result)}
				bound = 2
			}
			if test.repair != "" {
				r.Phases.Events = append(r.Phases.Events, phaseEvent(10, test.repair, "a"))
			}
			got := taskPhases(&CycleOutcome{StartedAt: phaseTime(0), EffectiveAt: phaseTime(10), Reason: DeliveryClosed}, []*RunSummary{r})
			want := TaskPhases{AfterReady: 10 * time.Minute}
			if !test.zero {
				want.UnknownWaits = []UnknownWait{unknownWait(WaitAfterReady, bound, 10)}
			}
			checkPhases(t, got, want)
		})
	}
}

func TestTaskPhasesRestarts(t *testing.T) {
	r := phaseRun(0, phaseEvent(0, ReadyConfirmed, "a"))
	r.FinishedAt = ptr(phaseTime(3))
	restart := phaseRun(600, phaseEvent(600, ReadyObserved, "a"))
	restart.CIObservations = []CIObservation{phaseCI(605, "a", CIPassed)}
	full := TaskPhases{AfterReady: 13 * time.Hour, UnknownWaits: []UnknownWait{unknownWait(WaitAfterReady, 0, 780)}}
	checkPhases(t, mergedPhases(780, "a", r), full)
	checkPhases(t, mergedPhases(780, "a", r, restart), full)
	r.CIObservations = []CIObservation{phaseCI(2, "a", CIPending)}
	full.UnknownWaits = []UnknownWait{unknownWait(WaitAfterReady, 2, 780)}
	checkPhases(t, mergedPhases(780, "a", r), full)
	restart.Phases.Events = append(restart.Phases.Events, phaseEvent(780, RepairConflict, "a"))
	checkPhases(t, taskPhases(&CycleOutcome{StartedAt: phaseTime(0), EffectiveAt: phaseTime(780), Reason: DeliveryClosed}, []*RunSummary{r, restart}), full)
	restart.Phases.Events = restart.Phases.Events[:1]
	r.CIObservations = []CIObservation{phaseCI(2, "a", CIPassed)}
	checkPhases(t, mergedPhases(780, "a", r, restart), TaskPhases{AfterReady: 13 * time.Hour, FinalWait: &ReadySplit{CI: 2 * time.Minute, Merge: 778 * time.Minute}, HumanWaits: []HumanWait{mergeWait(2, 780, true)}})
	full.UnknownWaits = []UnknownWait{unknownWait(WaitAfterReady, 0, 780)}
	checkPhases(t, mergedPhases(780, "external", r), full)
	checkPhases(t, mergedPhases(780, "", r), full)
	r.Phases.Events = nil
	r.CIObservations = nil
	restart.DeliveryMilestones = []DeliveryMilestone{{Time: restart.StartedAt, Kind: MilestoneReady, HeadSHA: "a"}}
	checkPhases(t, mergedPhases(780, "a", r, restart), TaskPhases{AfterReadyUnknown: true, Other: 13 * time.Hour, UnknownWaits: []UnknownWait{{Reason: WaitAfterReady}}})
}

func TestTaskPhasesDraft(t *testing.T) {
	r := phaseRun(0, phaseEvent(0, ReadyConfirmed, "a"), phaseEvent(60, DraftObserved, "a"), phaseEvent(760, ReadyObserved, "a"))
	r.CIObservations = []CIObservation{phaseCI(5, "a", CIPassed)}
	checkPhases(t, mergedPhases(780, "a", r), TaskPhases{AfterReady: time.Hour, AfterReadyUnknown: true, Other: 12 * time.Hour,
		HumanWaits: []HumanWait{mergeWait(5, 60, false)}, UnknownWaits: []UnknownWait{unknownWait(WaitDraft, 60, 780)}})
	r.Phases.Events[2] = phaseEvent(760, ReadyConfirmed, "a")
	checkPhases(t, mergedPhases(780, "a", r), TaskPhases{AfterReady: 80 * time.Minute, Other: 700 * time.Minute, FinalWait: &ReadySplit{Merge: 20 * time.Minute},
		HumanWaits: []HumanWait{mergeWait(5, 60, false), mergeWait(760, 780, true)}, UnknownWaits: []UnknownWait{unknownWait(WaitDraft, 60, 760)}})
}

func TestTaskPhasesEscalation(t *testing.T) {
	r := phaseRun(0)
	r.Status, r.FinishedAt = StatusEscalated, ptr(phaseTime(60))
	for _, reason := range []DeliveryKind{DeliveryMerged, DeliveryClosed, ""} {
		c := &CycleOutcome{StartedAt: phaseTime(0), EffectiveAt: phaseTime(720), Reason: reason}
		want := UnknownWait{Reason: WaitEscalation}
		if reason != "" {
			want = unknownWait(WaitEscalation, 60, 720)
		}
		checkPhases(t, taskPhases(c, []*RunSummary{r}), TaskPhases{Other: 12 * time.Hour, AfterReadyUnknown: reason == DeliveryMerged, UnknownWaits: []UnknownWait{want}})
	}
	next := phaseRun(120, phaseEvent(150, ReadyConfirmed, "a"))
	next.Kind, next.RetryCause = KindResume, RetryCauseManual
	next.Steps = []Step{phaseStep(fixStageID, 130, 150)}
	next.CIObservations = []CIObservation{phaseCI(155, "a", CIPassed)}
	r.Phases.LimitPauses = []LimitPause{phasePause(80, 90)}
	checkPhases(t, mergedPhases(180, "a", r, next), TaskPhases{Fix: 20 * time.Minute, LimitPause: 10 * time.Minute, AfterReady: 30 * time.Minute, Other: 120 * time.Minute,
		FinalWait: &ReadySplit{CI: 5 * time.Minute, Merge: 25 * time.Minute}, HumanWaits: []HumanWait{
			{Reason: WaitEscalation, Start: phaseTime(60), End: phaseTime(80)}, {Reason: WaitEscalation, Start: phaseTime(90), End: phaseTime(120)}, mergeWait(155, 180, true)}})
}

func TestTaskPhasesRandomOverlap(t *testing.T) {
	rng := rand.New(rand.NewSource(580))
	stages := []string{implementationStageID, reviewStageID, fixStageID, StageIDConflictRepair}
	for n := 0; n < 200; n++ {
		r := phaseRun(0, phaseEvent(20, ReadyConfirmed, "a"))
		r.CIObservations = []CIObservation{phaseCI(40, "a", CIPassed)}
		var counts [7]time.Duration
		var phases [120]int
		for i := range phases {
			phases[i] = 6
			if i >= 20 {
				phases[i] = 5
			}
		}
		for j := 0; j < 20; j++ {
			kind, start := rng.Intn(5), rng.Intn(140)-10
			end := start + rng.Intn(25)
			if kind == 4 {
				r.Phases.LimitPauses = append(r.Phases.LimitPauses, phasePause(start, end))
			} else {
				r.Steps = append(r.Steps, phaseStep(stages[kind], start, end))
			}
			for i := max(0, start); i < min(len(phases), end); i++ {
				phases[i] = min(kind, phases[i])
			}
		}
		got := mergedPhases(120, "a", r)
		var total time.Duration
		for i, k := range phases {
			counts[k] += time.Minute
			waiting := 0
			for _, w := range got.HumanWaits {
				if !phaseTime(i).Before(w.Start) && phaseTime(i).Before(w.End) {
					waiting++
				}
			}
			if waiting > 1 || (waiting == 1) != (k == 5 && i >= 40) {
				t.Fatalf("case %d minute %d: %+v", n, i, got)
			}
		}
		actual := [7]time.Duration{got.Coding, got.Review, got.Fix, got.ConflictRepair, got.LimitPause, got.AfterReady, got.Other}
		for _, d := range actual {
			total += d
		}
		if total != 2*time.Hour || counts != actual {
			t.Fatalf("case %d: %v, want %v", n, actual, counts)
		}
	}
}

func TestTaskPhasesRandomReadyGaps(t *testing.T) {
	rng := rand.New(rand.NewSource(583))
	for n := 0; n < 200; n++ {
		var runs []*RunSummary
		var want TaskPhases
		now := 0
		advance := func() int {
			now += 1 + rng.Intn(60)
			return now
		}
		run := phaseRun(0, phaseEvent(0, ReadyConfirmed, "a"))
		for count := 1 + rng.Intn(8); count > 0; count-- {
			start := now
			ci, repair := advance(), advance()
			kind, result := RepairCI, CIFailed
			if rng.Intn(2) == 0 {
				kind, result = RepairConflict, CIPending
			}
			if rng.Intn(2) == 0 {
				result = CIPassed
				want.HumanWaits = append(want.HumanWaits, mergeWait(ci, repair, false))
			}
			want.AfterReady += time.Duration(repair-start) * time.Minute
			run.CIObservations = []CIObservation{phaseCI(ci, "a", result)}
			run.Phases.Events = append(run.Phases.Events, phaseEvent(repair, kind, "a"))
			stop, restart := advance(), advance()
			run.Status, run.FinishedAt = StatusInterrupted, ptr(phaseTime(stop))
			runs = append(runs, run)
			switch rng.Intn(6) {
			case 0:
				run.Phases.Events = append(run.Phases.Events, phaseEvent(repair, RepairDraft, "a"))
				run = phaseRun(restart, phaseEvent(advance(), ReadyConfirmed, "a"))
				run.Kind = KindResume
			case 1:
				run.Status = StatusEscalated
				want.HumanWaits = append(want.HumanWaits, HumanWait{Reason: WaitEscalation, Start: phaseTime(stop), End: phaseTime(restart)})
				run = phaseRun(restart, phaseEvent(advance(), ReadyConfirmed, "a"))
				run.Kind = KindResume
			case 2:
				run.PRClosure = &DeliveryEvidence{Kind: DeliveryClosed, At: phaseTime(restart), PRURL: cyclePR1}
				want.AfterReadyUnknown = true
				want.UnknownWaits = append(want.UnknownWaits, unknownWait(WaitAfterReady, stop, restart))
				ready := advance()
				run = phaseRun(ready, phaseEvent(ready, ReadyConfirmed, "a"))
			default:
				for recovered := rng.Intn(4); recovered > 0; recovered-- {
					runs = append(runs, phaseRun(restart, phaseEvent(restart, ReadyObserved, "a")))
					restart = advance()
				}
				want.AfterReadyUnknown = true
				want.UnknownWaits = append(want.UnknownWaits, unknownWait(WaitAfterReady, stop, restart))
				run = phaseRun(restart, phaseEvent(restart, ReadyObserved, "a"), phaseEvent(restart, RepairConflict, "a"), phaseEvent(advance(), ReadyConfirmed, "a"))
			}
		}
		start := now
		pass, merge := advance(), advance()
		run.FinishedAt = ptr(phaseTime(merge))
		run.CIObservations = []CIObservation{phaseCI(pass, "a", CIPassed)}
		want.HumanWaits = append(want.HumanWaits, mergeWait(pass, merge, true))
		want.FinalWait = &ReadySplit{CI: time.Duration(pass-start) * time.Minute, Merge: time.Duration(merge-pass) * time.Minute}
		want.AfterReady += time.Duration(merge-start) * time.Minute
		want.Other = time.Duration(merge)*time.Minute - want.AfterReady
		checkPhases(t, mergedPhases(merge, "a", append(runs, run)...), want)
	}
}

func TestTaskPhasesStartup(t *testing.T) {
	s, _ := openTest(t)
	legacy := RunSummary{Kind: KindIssue, IssueNumber: 1, Status: StatusSucceeded, StartedAt: phaseTime(0), FinishedAt: ptr(phaseTime(30)),
		DeliveryMilestones: []DeliveryMilestone{{Kind: MilestoneReady, Time: phaseTime(10)}},
		Delivery:           &DeliveryEvidence{Kind: DeliveryMerged, At: phaseTime(30), HeadSHA: "a"},
		Steps:              []Step{{StageID: implementationStageID, WaitMS: 600000, StartedAt: ptr(phaseTime(10)), FinishedAt: ptr(phaseTime(15))}}}
	writeDailyRun(t, s, legacy)
	crash := phaseRun(60)
	crash.IssueNumber, crash.Kind, crash.Status = 2, KindIssue, StatusRunning
	crash.Phases.LimitPauses = []LimitPause{{Start: phaseTime(65), Provider: "claude"}}
	writeDailyRun(t, s, *crash)
	now := phaseTime(90)
	closeWriter(t, openDailyWriter(t, s, func() time.Time { return now }, nil))
	f := mustReadTasks(t, s)
	if len(f.Tasks) != 2 || f.PhasesStartedAt == nil || !f.PhasesStartedAt.Equal(phaseTime(60)) {
		t.Fatalf("file: %+v", f)
	}
	checkPhases(t, f.Tasks[0].Phases, TaskPhases{LimitPauseUnknown: true, Other: 30 * time.Minute})
	checkPhases(t, f.Tasks[1].Phases, TaskPhases{Coding: 5 * time.Minute, LimitPauseUnknown: true, AfterReadyUnknown: true, Other: 25 * time.Minute, UnknownWaits: []UnknownWait{{Reason: WaitAfterReady}}})
}

func TestTaskPhasesMergeDuringDowntime(t *testing.T) {
	h := newHeartbeatWriter(t, 1)
	h.waitState(t, 1, nil)
	start := h.clock.Now()
	r, err := h.w.Begin(RunSummary{Kind: KindIssue, IssueNumber: 7, PRURL: cyclePR1, Phases: &RunPhases{Events: []PhaseEvent{{Kind: ReadyConfirmed, Time: start, HeadSHA: "old"}}}})
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(t, 2, nil)
	pending := h.clock.Advance(2 * time.Minute)
	r.CIObservations = []CIObservation{{Time: start.Add(time.Minute), HeadSHA: "old", Conclusion: CIPassed}, {Time: pending, HeadSHA: "new", Conclusion: CIPending}}
	stopped := h.clock.Advance(time.Minute)
	r.Status, r.FinishedAt = StatusInterrupted, &stopped
	if !h.w.Update(r, nil) {
		t.Fatal("interruption dropped")
	}
	h.waitState(t, 3, nil)
	cycle := h.lastTasks(t)[0].CycleID
	merged := h.clock.Advance(13*time.Hour - 3*time.Minute)
	if !h.w.SettleCycle(cycle, DeliveryEvidence{Kind: DeliveryMerged, PRURL: cyclePR1, At: merged, HeadSHA: "new"}) {
		t.Fatal("merge dropped")
	}
	h.waitState(t, 4, nil)
	checkPhases(t, h.lastTasks(t)[0].Phases, TaskPhases{AfterReady: 13 * time.Hour, UnknownWaits: []UnknownWait{{Reason: WaitAfterReady, Start: &pending, End: &merged}}})
}

func TestTaskPhasesRetryCutsHumanWait(t *testing.T) {
	r := phaseRun(0, phaseEvent(0, ReadyConfirmed, "a"))
	r.CIObservations = []CIObservation{phaseCI(5, "a", CIPassed)}
	r.FinishedAt = ptr(phaseTime(10))
	r.Status = StatusEscalated
	retry := phaseRun(20)
	retry.RetryCause = RetryCauseManual
	retry.FinishedAt = ptr(phaseTime(30))
	checkPhases(t, mergedPhases(40, "a", r, retry), TaskPhases{AfterReady: 40 * time.Minute,
		FinalWait:  &ReadySplit{CI: 5 * time.Minute, Merge: 35 * time.Minute},
		HumanWaits: []HumanWait{mergeWait(5, 20, true), mergeWait(30, 40, true)}})
}

func TestTaskPhasesReadOldFile(t *testing.T) {
	old := TasksFile{SchemaVersion: 1, Tasks: []TaskRecord{{CycleID: "cycle", Status: TaskFailed, StartedAt: phaseTime(0), EndedAt: phaseTime(10)}}}
	data, err := encodeTasks(old)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeTasks(data)
	if err != nil || got.PhasesStartedAt != nil || got.Tasks[0].Phases != nil {
		t.Fatalf("old file = %+v, %v", got, err)
	}
}

func TestTaskPhasesClosureAndSnapshot(t *testing.T) {
	r := phaseRun(0, phaseEvent(0, ReadyConfirmed, "a"))
	r.CIObservations = []CIObservation{phaseCI(5, "a", CIPassed)}
	r.DeliveryMilestones = []DeliveryMilestone{{Kind: MilestoneClosed, Time: phaseTime(20)}}
	c := CycleOutcome{StartedAt: phaseTime(0), EffectiveAt: phaseTime(25)}
	checkPhases(t, taskPhases(&c, []*RunSummary{r}), TaskPhases{AfterReady: 20 * time.Minute, Other: 5 * time.Minute, HumanWaits: []HumanWait{mergeWait(5, 20, false)}})
	if snapshotSummary(*r).Phases != nil || r.Phases == nil {
		t.Fatal("phase data escaped into a dashboard snapshot or was lost")
	}
}

func TestTaskPhasesInterruptedPauseDuringWait(t *testing.T) {
	r := phaseRun(0, phaseEvent(0, ReadyConfirmed, "a"))
	r.CIObservations = []CIObservation{phaseCI(5, "a", CIPassed)}
	r.UpdatedAt = phaseTime(50)
	r.Phases.LimitPauses = []LimitPause{phasePause(10, 15), {Start: phaseTime(20)}}
	checkPhases(t, mergedPhases(50, "a", r), TaskPhases{AfterReady: 15 * time.Minute, LimitPause: 5 * time.Minute, LimitPauseUnknown: true, Other: 30 * time.Minute,
		FinalWait: &ReadySplit{CI: 5 * time.Minute, Merge: 10 * time.Minute}, HumanWaits: []HumanWait{mergeWait(5, 10, true), mergeWait(15, 20, true)}})
}

func TestTaskPhasesObservedBounds(t *testing.T) {
	r := phaseRun(10, phaseEvent(10, ReadyObserved, "a"))
	foreign := phaseCI(50, "a", CIPending)
	foreign.PRURL = cyclePR2
	r.CIObservations = []CIObservation{phaseCI(8, "a", CIFailed), phaseCI(12, "a", CIPending), phaseCI(15, "a", CIPassed),
		phaseCI(30, "b", CIFailed), foreign, phaseCI(70, "a", CIFailed)}
	want := TaskPhases{AfterReadyUnknown: true, Other: time.Hour, UnknownWaits: []UnknownWait{unknownWait(WaitAfterReady, 12, 60)}}
	checkPhases(t, mergedPhases(60, "A", r), want)
	want.UnknownWaits[0] = unknownWait(WaitAfterReady, 30, 60)
	checkPhases(t, mergedPhases(60, "b", r), want)
	want.UnknownWaits[0] = UnknownWait{Reason: WaitAfterReady}
	checkPhases(t, mergedPhases(60, "unseen", r), want)
	r.CIObservations = r.CIObservations[:1]
	checkPhases(t, mergedPhases(60, "a", r), want)
	r.CIObservations = []CIObservation{phaseCI(12, "a", CIPending)}
	next := phaseRun(20, phaseEvent(20, ReadyObserved, "a"))
	next.CIObservations = []CIObservation{phaseCI(25, "a", CIFailed)}
	want.UnknownWaits[0] = unknownWait(WaitAfterReady, 25, 60)
	checkPhases(t, mergedPhases(60, "a", r, next), want)
	next.Phases.Events = append(next.Phases.Events, phaseEvent(25, RepairCI, "a"), phaseEvent(40, ReadyConfirmed, "b"))
	next.CIObservations = append(next.CIObservations, phaseCI(45, "b", CIPassed))
	checkPhases(t, mergedPhases(60, "b", r, next), TaskPhases{AfterReadyUnknown: true, Other: 40 * time.Minute, AfterReady: 20 * time.Minute,
		FinalWait: &ReadySplit{CI: 5 * time.Minute, Merge: 15 * time.Minute}, HumanWaits: []HumanWait{mergeWait(45, 60, true)},
		UnknownWaits: []UnknownWait{unknownWait(WaitAfterReady, 25, 25)}})
}

func TestTaskPhasesObservedEnd(t *testing.T) {
	r := phaseRun(10, phaseEvent(10, ReadyObserved, "a"), phaseEvent(30, DraftObserved, "a"))
	r.CIObservations = []CIObservation{phaseCI(12, "a", CIPending), phaseCI(40, "a", CIFailed)}
	checkPhases(t, mergedPhases(60, "a", r), TaskPhases{AfterReadyUnknown: true, Other: time.Hour,
		UnknownWaits: []UnknownWait{unknownWait(WaitAfterReady, 12, 30), unknownWait(WaitDraft, 30, 60)}})
	r.Phases.Events = r.Phases.Events[:1]
	r.DeliveryMilestones = []DeliveryMilestone{{Kind: MilestoneClosed, Time: phaseTime(30)}}
	c := CycleOutcome{StartedAt: phaseTime(0), EffectiveAt: phaseTime(60)}
	checkPhases(t, taskPhases(&c, []*RunSummary{r}), TaskPhases{AfterReadyUnknown: true, Other: time.Hour,
		UnknownWaits: []UnknownWait{unknownWait(WaitAfterReady, 12, 30)}})
}

func TestTaskPhasesObservedEscalation(t *testing.T) {
	r := phaseRun(0, phaseEvent(10, ReadyObserved, "a"))
	r.Status, r.FinishedAt = StatusEscalated, ptr(phaseTime(60))
	r.CIObservations = []CIObservation{phaseCI(12, "a", CIPending)}
	want := TaskPhases{AfterReadyUnknown: true, Other: 90 * time.Minute,
		UnknownWaits: []UnknownWait{unknownWait(WaitAfterReady, 12, 90), unknownWait(WaitEscalation, 60, 90)}}
	checkPhases(t, mergedPhases(90, "a", r), want)
	r.Phases = nil
	r.DeliveryMilestones = []DeliveryMilestone{
		{Kind: MilestoneReady, Time: phaseTime(10), HeadSHA: "a"},
		{Kind: MilestoneRepairStarted, Time: phaseTime(50), HeadSHA: "a"},
	}
	want.LimitPauseUnknown = true
	want.UnknownWaits[0] = unknownWait(WaitAfterReady, 12, 50)
	checkPhases(t, mergedPhases(90, "a", r), want)
	r.CIObservations = nil
	want.UnknownWaits[0] = UnknownWait{Reason: WaitAfterReady}
	checkPhases(t, mergedPhases(90, "a", r), want)
	r.DeliveryMilestones = append(r.DeliveryMilestones, DeliveryMilestone{Kind: MilestoneReady, Time: phaseTime(55), HeadSHA: "b"})
	r.CIObservations = []CIObservation{phaseCI(56, "b", CIPending)}
	want.UnknownWaits = []UnknownWait{{Reason: WaitAfterReady}, unknownWait(WaitAfterReady, 56, 90), unknownWait(WaitEscalation, 60, 90)}
	checkPhases(t, mergedPhases(90, "b", r), want)
}

func TestTaskPhasesMergeDuringRepair(t *testing.T) {
	r := phaseRun(0, phaseEvent(0, ReadyConfirmed, "a"), phaseEvent(10, RepairCI, "a"))
	r.CIObservations = []CIObservation{phaseCI(10, "a", CIFailed)}
	r.Steps = []Step{phaseStep(fixStageID, 10, 25)}
	r.Status, r.Stage, r.Summary = StatusSucceeded, StageCompleted, SummaryMerged
	want := TaskPhases{AfterReady: 10 * time.Minute, Fix: 10 * time.Minute}
	checkPhases(t, mergedPhases(20, "a", r), want)
	r.Phases.Events[0].Kind = ReadyObserved
	checkPhases(t, mergedPhases(20, "a", r), TaskPhases{AfterReadyUnknown: true, Other: 10 * time.Minute, Fix: 10 * time.Minute,
		UnknownWaits: []UnknownWait{unknownWait(WaitAfterReady, 10, 10)}})
	r.Phases.Events[0].Kind = ReadyConfirmed
	r.Status, r.Stage, r.Summary = StatusInterrupted, StageFixing, ""
	want.AfterReadyUnknown = true
	want.UnknownWaits = []UnknownWait{{Reason: WaitAfterReady}}
	checkPhases(t, mergedPhases(20, "a", r), want)
}

func TestTaskPhasesMissingReadyEvent(t *testing.T) {
	r := phaseRun(0)
	r.CIObservations = []CIObservation{phaseCI(12, "a", CIPending)}
	want := TaskPhases{AfterReadyUnknown: true, Other: time.Hour, UnknownWaits: []UnknownWait{unknownWait(WaitAfterReady, 12, 60)}}
	checkPhases(t, mergedPhases(60, "a", r), want)
	r.Phases = nil
	want.LimitPauseUnknown = true
	checkPhases(t, mergedPhases(60, "a", r), want)
}

func TestTaskPhasesEscalationClosure(t *testing.T) {
	r := phaseRun(0, phaseEvent(10, ReadyObserved, "a"))
	r.Status, r.FinishedAt = StatusEscalated, ptr(phaseTime(30))
	r.CIObservations = []CIObservation{phaseCI(10, "a", CIPending)}
	r.DeliveryMilestones = []DeliveryMilestone{{Kind: MilestoneClosed, Time: phaseTime(50)}}
	c := CycleOutcome{StartedAt: phaseTime(0), EffectiveAt: phaseTime(60)}
	want := TaskPhases{AfterReadyUnknown: true, Other: time.Hour, UnknownWaits: []UnknownWait{unknownWait(WaitAfterReady, 10, 50), unknownWait(WaitEscalation, 30, 50)}}
	checkPhases(t, taskPhases(&c, []*RunSummary{r}), want)
	r.FinishedAt = nil
	want.UnknownWaits[1] = UnknownWait{Reason: WaitEscalation}
	checkPhases(t, taskPhases(&c, []*RunSummary{r}), want)
}

func TestTaskPhasesInterruptedRepair(t *testing.T) {
	for _, kind := range []string{RepairCI, RepairConflict} {
		t.Run(kind, func(t *testing.T) {
			r := phaseRun(0, phaseEvent(0, ReadyConfirmed, "a"), phaseEvent(10, kind, "a"))
			r.Status, r.FinishedAt = StatusInterrupted, ptr(phaseTime(12))
			r.CIObservations = []CIObservation{phaseCI(10, "a", CIFailed)}
			closed := CycleOutcome{StartedAt: phaseTime(0), EffectiveAt: phaseTime(612), PRURL: cyclePR1, Reason: DeliveryClosed}
			want := TaskPhases{AfterReady: 10 * time.Minute, Other: 602 * time.Minute, AfterReadyUnknown: true,
				UnknownWaits: []UnknownWait{unknownWait(WaitAfterReady, 12, 612)}}
			checkPhases(t, taskPhases(&closed, []*RunSummary{r}), want)
			checkPhases(t, mergedPhases(612, "a", r), want)

			recovered := phaseRun(600, phaseEvent(600, ReadyObserved, "a"))
			recovered.CIObservations = []CIObservation{phaseCI(605, "a", CIPassed)}
			checkPhases(t, mergedPhases(612, "a", r, recovered), want)
			recovered.Phases.Events = append(recovered.Phases.Events, phaseEvent(612, DraftObserved, "a"))
			draft := want
			draft.Other += time.Hour
			draft.UnknownWaits = append(draft.UnknownWaits, unknownWait(WaitDraft, 612, 672))
			checkPhases(t, mergedPhases(672, "a", r, recovered), draft)

			replacement := phaseRun(612, phaseEvent(620, ReadyConfirmed, "b"))
			replacement.PRURL = cyclePR2
			replacement.CIObservations = []CIObservation{phaseCI(625, "b", CIPassed)}
			merged := CycleOutcome{StartedAt: phaseTime(0), EffectiveAt: phaseTime(640), PRURL: cyclePR2, Reason: DeliveryMerged, mergedHead: "b"}
			want.Other += 8 * time.Minute
			want.AfterReady += 20 * time.Minute
			want.FinalWait = &ReadySplit{CI: 5 * time.Minute, Merge: 15 * time.Minute}
			want.HumanWaits = []HumanWait{mergeWait(625, 640, true)}
			checkPhases(t, taskPhases(&merged, []*RunSummary{r, replacement}), want)
			r.PRClosure = &DeliveryEvidence{Kind: DeliveryClosed, At: phaseTime(500), PRURL: cyclePR1}
			want.UnknownWaits = []UnknownWait{unknownWait(WaitAfterReady, 12, 500)}
			checkPhases(t, taskPhases(&merged, []*RunSummary{r, replacement}), want)

			r.PRClosure, r.FinishedAt, r.UpdatedAt = nil, nil, phaseTime(600)
			want.UnknownWaits = []UnknownWait{{Reason: WaitAfterReady}}
			checkPhases(t, taskPhases(&merged, []*RunSummary{r, replacement}), want)
			r.Phases.Events = append(r.Phases.Events, phaseEvent(11, RepairDraft, "a"))
			want.AfterReadyUnknown, want.UnknownWaits = false, nil
			checkPhases(t, taskPhases(&merged, []*RunSummary{r, replacement}), want)
		})
	}
}

func TestTaskPhasesInterruptedRepairResume(t *testing.T) {
	r := phaseRun(0, phaseEvent(0, ReadyConfirmed, "a"), phaseEvent(10, RepairCI, "a"))
	r.Status, r.FinishedAt = StatusInterrupted, ptr(phaseTime(12))
	r.CIObservations = []CIObservation{phaseCI(10, "a", CIFailed)}
	retry := phaseRun(20)
	retry.Kind, retry.FinishedAt = KindResume, ptr(phaseTime(25))
	resume := phaseRun(30, phaseEvent(40, ReadyConfirmed, "b"))
	resume.Kind, resume.FinishedAt = KindResume, ptr(phaseTime(50))
	resume.CIObservations = []CIObservation{phaseCI(42, "b", CIPassed)}
	want := TaskPhases{AfterReady: 20 * time.Minute, Other: 30 * time.Minute, FinalWait: &ReadySplit{CI: 2 * time.Minute, Merge: 8 * time.Minute},
		HumanWaits: []HumanWait{mergeWait(42, 50, true)}, AfterReadyUnknown: true,
		UnknownWaits: []UnknownWait{unknownWait(WaitAfterReady, 12, 20), unknownWait(WaitAfterReady, 25, 30)}}
	checkPhases(t, mergedPhases(50, "b", r, retry, resume), want)
	want.AfterReadyUnknown, want.UnknownWaits = false, nil
	r.Phases.Events = append(r.Phases.Events, phaseEvent(11, RepairDraft, "a"))
	checkPhases(t, mergedPhases(50, "b", r, retry, resume), want)
	r.Phases.Events = r.Phases.Events[:2]
	resume.StartedAt = phaseTime(12)
	checkPhases(t, mergedPhases(50, "b", r, resume), want)
	checkPhases(t, mergedPhases(12, "a", r), TaskPhases{AfterReady: 10 * time.Minute, Other: 2 * time.Minute})
}

func TestTaskPhasesCrashBeforeReadyRecord(t *testing.T) {
	r := phaseRun(0)
	r.Status, r.Stage, r.UpdatedAt = StatusInterrupted, StagePublishingPR, phaseTime(90)
	c := CycleOutcome{StartedAt: phaseTime(0), EffectiveAt: phaseTime(60), Reason: DeliveryClosed, PRURL: cyclePR1}
	want := TaskPhases{Other: time.Hour, AfterReadyUnknown: true, UnknownWaits: []UnknownWait{{Reason: WaitAfterReady}}}
	checkPhases(t, taskPhases(&c, []*RunSummary{r}), want)
	r.Stage = StageReviewing
	r.DeliveryMilestones = []DeliveryMilestone{{Kind: MilestoneApproved, Time: phaseTime(5), HeadSHA: "a"}}
	checkPhases(t, taskPhases(&c, []*RunSummary{r}), want)
	r.DeliveryMilestones = nil
	checkPhases(t, taskPhases(&c, []*RunSummary{r}), TaskPhases{Other: time.Hour})
}

func TestTaskPhasesEscalatedRepairRetry(t *testing.T) {
	r := phaseRun(0, phaseEvent(0, ReadyConfirmed, "a"), phaseEvent(10, RepairConflict, "a"))
	r.Status, r.FinishedAt = StatusEscalated, ptr(phaseTime(12))
	r.CIObservations = []CIObservation{phaseCI(5, "a", CIPending)}
	retry := phaseRun(20)
	retry.Kind, retry.FinishedAt = KindResume, ptr(phaseTime(25))
	c := CycleOutcome{StartedAt: phaseTime(0), EffectiveAt: phaseTime(60), Reason: DeliveryClosed, PRURL: cyclePR1}
	want := TaskPhases{AfterReady: 10 * time.Minute, Other: 50 * time.Minute, AfterReadyUnknown: true,
		HumanWaits:   []HumanWait{{Reason: WaitEscalation, Start: phaseTime(12), End: phaseTime(20)}},
		UnknownWaits: []UnknownWait{unknownWait(WaitAfterReady, 25, 60)}}
	checkPhases(t, taskPhases(&c, []*RunSummary{r, retry}), want)
	retry.Phases.Events = []PhaseEvent{phaseEvent(20, ReadyObserved, "a"), phaseEvent(20, RepairCI, "a"), phaseEvent(25, RepairDraft, "a")}
	want.UnknownWaits = []UnknownWait{unknownWait(WaitAfterReady, 20, 20)}
	checkPhases(t, taskPhases(&c, []*RunSummary{r, retry}), want)
}
