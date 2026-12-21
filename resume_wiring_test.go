package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/factory"
	"dumb-factory/internal/store"
)

func TestResumeTelemetryRecordsOnlySafeAcceptanceAndOutcome(t *testing.T) {
	env := startTeleEnvAt(t, t.TempDir(), 2, nil)
	head, next := strings.Repeat("a", 40), strings.Repeat("b", 40)
	prURL := "https://github.com/o/r/pull/116"
	request := store.ResumeRequest{ID: "request-116", PR: 116, ObservedSHA: head}
	decision := delivery.ResumeDecision{Action: delivery.ResumeActionFix, Round: 1}
	trace := env.tele.beginResume(request, 1, 97, prURL, decision, true)
	result := delivery.ResumeResult{
		Target: delivery.ResumeTarget{PR: 116, Head: next}, Action: delivery.ResumeActionPromote, Round: 2,
		PRURL: prURL,
	}
	trace.outcome(result, resumeFailureReason(result, nil))
	trace.finish(factory.WorkMerged)

	request.ID = "request-117"
	request.PR = 117
	failTrace := env.tele.beginResume(request, 2, 98, "https://github.com/o/r/pull/117", decision, false)
	raw := "RAW-HARNESS-ERROR /private/checkout"
	err := &delivery.ResumeRefusal{Code: delivery.ResumeRefusedHeadChanged, Detail: raw, Err: errors.New(raw)}
	result = delivery.ResumeResult{Target: delivery.ResumeTarget{PR: 117, Head: head},
		LastStep: delivery.ResumeStepResult{Err: errors.New(raw)}}
	failTrace.outcome(result, resumeFailureReason(result, err))

	runs := env.runs()
	st := env.store()
	for _, tc := range []struct {
		issue, pr, slot                        int
		id, accepted, outcome, finalHead, step string
		round                                  int
		status                                 store.Status
	}{
		{97, 116, 1, "request-116", "reply-write-failed", "ready", next, "promote", 2, store.StatusSucceeded},
		{98, 117, 2, "request-117", "accepted", "head-changed", head, "fix", 1, store.StatusFailed},
	} {
		run := runForIssue(t, runs, tc.issue)
		if run.Slot != tc.slot || run.Kind != store.KindResume || run.Status != tc.status {
			t.Fatalf("run = %+v", run)
		}
		log, err := st.ReadEvents(run.RunID)
		if err != nil {
			t.Fatal(err)
		}
		var events []store.Event
		for _, event := range log.Events {
			if event.Resume != nil {
				events = append(events, event)
			}
		}
		accepted := store.ResumeEvent{RequestID: tc.id, PR: tc.pr, HeadSHA: head, Step: "fix", Round: 1, Reason: tc.accepted}
		outcome := store.ResumeEvent{RequestID: tc.id, PR: tc.pr, HeadSHA: tc.finalHead, Step: tc.step, Round: tc.round, Reason: tc.outcome}
		if len(events) != 2 || events[0].Type != store.EventResumeAccepted || *events[0].Resume != accepted ||
			events[1].Type != store.EventResumeOutcome || *events[1].Resume != outcome {
			t.Fatalf("resume events = %+v", log.Events)
		}
		dir, err := st.RunDir(run.RunID)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, store.EventsFileName))
		if err != nil || strings.Contains(string(data), "RAW-HARNESS-ERROR") || strings.Contains(string(data), "/private/checkout") {
			t.Fatalf("unsafe events or unreadable log: %s, %v", data, err)
		}
	}
}
