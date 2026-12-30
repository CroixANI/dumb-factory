package delivery

import (
	"context"
	"strings"

	"dumb-factory/internal/repocmd"
	"dumb-factory/internal/store"
)

const (
	roleSetup = "setup"
	roleCheck = "check"
)

func tracedRepositoryCommand(ctx context.Context, role, name string, r repocmd.Runner, args []string) repocmd.Result {
	tr := traceFrom(ctx)
	sr := tr.startHostStep(role, roundFrom(ctx))
	res := r.Run(ctx, args)
	tr.finishStep(sr, stepOutcome{status: repositoryCommandStatus(res), summary: repositoryCommandSummary(name, res)})
	return res
}

func (tr *runTrace) startHostStep(role string, round int) *stepRun {
	if tr == nil {
		return nil
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished {
		return nil
	}
	kind := stepKind{stage: tr.sum.Stage, stageID: repositoryCommandStageID(role), role: role, worker: workerHost}
	sr := &stepRun{
		slot:    tr.sum.CurrentSlot(),
		kind:    kind,
		round:   round,
		attempt: tr.sum.NextAttempt(kind.stageID),
		started: tr.t.w.Now(),
	}
	active := sr.activeStep(tr.blueprint)
	tr.active, tr.sum.ActiveStep = sr, &active
	tr.setStage(kind.stage, store.Event{StageID: kind.stageID, WorkerID: kind.worker, Attempt: sr.attempt}, "")
	return sr
}

func repositoryCommandStageID(role string) string {
	if role == roleSetup {
		return store.StageIDSetup
	}
	return store.StageIDCheck
}

func repositoryCommandStatus(res repocmd.Result) string {
	switch {
	case res.Outcome == repocmd.Canceled:
		return stepStatusCanceled
	case len(res.Changed) > 0, res.Cause != nil:
		return stepStatusError
	case res.Outcome == repocmd.TimedOut:
		return store.StepStatusTimedOut
	case res.Outcome == repocmd.Failed:
		return store.StepStatusFailed
	}
	return store.StepStatusSuccess
}

func repositoryCommandSummary(name string, res repocmd.Result) string {
	if name == "" {
		name = strings.Join(res.Args, " ")
	}
	if err := res.Err(); err != nil {
		return name + ": " + err.Error()
	}
	return name + ": passed"
}
