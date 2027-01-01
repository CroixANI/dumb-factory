package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/repoid"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

const maxCIAttempts = 3
const ciExhausted escalationReason = "CI is still failing after three recovery attempts"
const ciBlocked escalationReason = "check GitHub Actions annotations, payment status and spending limits before retrying"
const ciUnsafe escalationReason = "CI recovery could not safely continue"

type ciHandler func(context.Context, github.PRSnapshot, *prRepairState) (conflictAction, error)

func (p publishedRepair) checkCI(ctx context.Context, s github.PRSnapshot, state *prRepairState) (conflictAction, error) {
	f, err := observeFailedCI(ctx, github.NewClient(nil), p.repo, s)
	if err != nil || f == nil {
		return conflictAction{}, err
	}
	p.ci = f
	return p.repair(ctx, s, state)
}

func (w *issueWorker) ciCoder(logger *slog.Logger, task taskPrompts) func(int) runner.Coder {
	return func(n int) runner.Coder {
		coder := w.newCoder(fmt.Sprintf("ci-fix-%d", n), logger)
		coder.HostChecks = coder.HostChecks && !task.archive
		return w.continuableFixCoder(coder)
	}
}

type ciRerun struct {
	RunID    int64
	Attempt  int
	Reserved time.Time
}

type ciBudget struct {
	PR       string
	Head     string
	Attempts int
	Run      int64
	Attempt  int
	Rerun    bool
	Reruns   []ciRerun `json:",omitempty"`
	Reserved time.Time
	Handoff  escalationReason
}

func loadCI(path, url string) (ciBudget, error) {
	var b ciBudget
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ciBudget{PR: url}, nil
	}
	if err != nil {
		return b, err
	}
	if err = json.Unmarshal(data, &b); err != nil || b.PR != url || b.Attempts < 0 || b.Attempts > maxCIAttempts || b.Run <= 0 || b.Attempt <= 0 {
		return b, errors.New("invalid CI recovery state")
	}
	if b.Rerun && len(b.Reruns) == 0 && b.Handoff == "" {
		b.Reruns = []ciRerun{{RunID: b.Run, Attempt: b.Attempt, Reserved: b.Reserved}}
	}
	if len(b.Reruns) > b.Attempts {
		return b, errors.New("invalid CI rerun count")
	}
	for _, reserved := range b.Reruns {
		if reserved.RunID <= 0 || reserved.Attempt <= 0 || reserved.Reserved.IsZero() {
			return b, errors.New("invalid CI rerun reservation")
		}
	}
	return b, nil
}

func (b ciBudget) rerunReservation(run int64, attempt int) *ciRerun {
	for i := range b.Reruns {
		reserved := &b.Reruns[i]
		if reserved.RunID == run && reserved.Attempt >= attempt {
			return reserved
		}
	}
	return nil
}

func (b ciBudget) save(path string) error {
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	return store.WriteFileAtomic(path, data)
}

func ciPath(repo string, number int) (string, error) {
	root, err := store.StateRoot()
	if err != nil {
		return "", err
	}
	owner, name, _ := repoid.Split(repo)
	dir, err := store.RepoDir(root, owner, name)
	if err != nil {
		return "", err
	}
	dir = filepath.Join(dir, "ci")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return filepath.Join(dir, fmt.Sprintf("pr-%d.json", number)), nil
}

func (r *conflictRepairer) recoverCI(ctx context.Context, s github.PRSnapshot, f *github.CIFailure, review bool, draft func(context.Context, string, string) error, newLoop func() *reviewLoop) (conflictAction, error) {
	path, err := ciPath(r.repo, s.Number)
	if err != nil {
		return conflictAction{}, err
	}
	return r.runCI(ctx, s, f, path, review, draft, newLoop, github.NewClient(nil))
}

func (r *conflictRepairer) runCI(ctx context.Context, s github.PRSnapshot, f *github.CIFailure, path string, review bool, draft func(context.Context, string, string) error, newLoop func() *reviewLoop, client *github.Client) (conflictAction, error) {
	b, err := loadCI(path, s.URL)
	if err != nil {
		return conflictAction{}, err
	}
	if b.Handoff != "" {
		return conflictAction{stop: true, outcome: monitorEscalated}, nil
	}
	duplicate := b.rerunReservation(f.RunID, f.Attempt)
	if duplicate != nil && time.Since(duplicate.Reserved) < 10*time.Minute {
		return conflictAction{}, nil
	}
	logger := r.log().With("pr_url", s.URL, "head", s.HeadSHA, "run_id", f.RunID, "run_attempt", f.Attempt)
	co, err := r.verifyCheckout(ctx, r.workDir, r.repo, r.branch)
	if err != nil || co.HeadSHA != s.HeadSHA {
		return conflictAction{}, errors.New("CI checkout or PR changed")
	}
	if client != nil {
		current, err := client.StillFailed(ctx, r.repo, s, f)
		if err != nil || !current || ctx.Err() != nil {
			return conflictAction{}, err
		}
	}
	fresh, err := r.publishedStep(s.HeadSHA, nil).read(ctx)
	if err != nil {
		if outcome, ok := endedPR(err); ok {
			return conflictAction{stop: true, outcome: outcome}, nil
		}
		return conflictAction{}, err
	}
	if err := ciMergeable(fresh); err != nil {
		logger.Info("CI recovery waits for a pull request that can merge", "attempts", b.Attempts, "err", err)
		return conflictAction{}, nil
	}
	b.Head, b.Run, b.Attempt, b.Rerun = s.HeadSHA, f.RunID, f.Attempt, f.Infrastructure
	handoff := func(reason escalationReason) (conflictAction, error) {
		switch r.verifyPublishedHead(ctx, s.HeadSHA) {
		case gateEnded:
			return conflictAction{stop: true, outcome: r.ended}, nil
		case gateCanceled:
			return conflictAction{stop: true, outcome: monitorCanceled}, nil
		}
		b.Handoff = reason
		logger.Error("CI recovery needs managing session", "attempts", b.Attempts, "reason", reason, "state", path)
		return conflictAction{stop: true, outcome: monitorEscalated, escalate: reason}, b.save(path)
	}
	if duplicate != nil {
		return handoff(ciUnsafe)
	}
	if f.Blocked {
		return handoff(ciBlocked)
	}
	if b.Attempts >= maxCIAttempts {
		return handoff(ciExhausted)
	}
	if err := shutdown.Admit(ctx); err != nil {
		logger.Info("CI recovery not started: stopped by shutdown", "attempts", b.Attempts)
		return conflictAction{stop: true, outcome: monitorCanceled}, nil
	}
	unreserved := b
	b.Attempts++
	b.Reserved = time.Now().UTC()
	if f.Infrastructure {
		b.Reruns = append(b.Reruns, ciRerun{RunID: f.RunID, Attempt: f.Attempt, Reserved: b.Reserved})
	}
	if err = b.save(path); err != nil {
		return conflictAction{}, err
	}
	traceFrom(ctx).phase(store.RepairCI, s.HeadSHA)
	logger.Info("CI recovery started", "attempt", b.Attempts, "infrastructure", f.Infrastructure)
	if f.Infrastructure {
		if err = client.RetryCI(ctx, r.repo, f.RunID); err != nil {
			return handoff(ciUnsafe)
		}
		return conflictAction{}, nil
	}
	prompt := prompts.CIRepair{Workflow: r.task.implement, PR: s.URL, Branch: r.branch, Head: s.HeadSHA,
		Attempt: b.Attempts, MaxAttempts: maxCIAttempts, RunID: f.RunID, Evidence: f.Evidence}.Render()
	var turn *agentTurn
	if r.coderTurn != nil {
		turn = r.coderTurn(ctx)
	}
	attempt := ciAttempt{r: r, logger: logger, turn: turn, snap: s, failed: f, client: client, number: b.Attempts}
	resp, runErr := attempt.run(ctx, prompt)
	if ctx.Err() == nil && errors.Is(runErr, errCoderHandoff) {
		b = unreserved
		return handoff(ciUnsafe)
	}
	if turn != nil && ctx.Err() == nil {
		outcome, ended := endedPR(runErr)
		switch {
		case ended:
			return conflictAction{stop: true, outcome: outcome}, unreserved.save(path)
		case errors.Is(runErr, errCIObsolete):
			logger.Info("interrupted CI recovery is no longer needed; its attempt is not spent", "attempts", unreserved.Attempts, "err", runErr)
			return conflictAction{}, unreserved.save(path)
		case errors.Is(runErr, errProviderPaused):
			logger.Info("CI recovery waits for provider quota; keeping its attempt", "provider", turn.agent.Provider, "attempts", unreserved.Attempts)
			return conflictAction{}, unreserved.save(path)
		case errors.Is(runErr, errCoderChanged):
			logger.Info("coder settings changed before launch; rechecking CI recovery", "attempts", unreserved.Attempts)
			if err := unreserved.save(path); err != nil {
				return conflictAction{}, err
			}
			return r.runCI(ctx, s, f, path, review, draft, newLoop, client)
		}
	}
	if shutdown.IsStopped(runErr) && ctx.Err() == nil {
		logger.Info("CI recovery not started: stopped by shutdown", "attempts", unreserved.Attempts)
		return conflictAction{stop: true, outcome: monitorCanceled}, unreserved.save(path)
	}
	if ctx.Err() != nil {
		return conflictAction{stop: true, outcome: monitorCanceled}, nil
	}
	co, err = r.verifyCheckout(ctx, r.workDir, r.repo, r.branch)
	if err != nil {
		return handoff(ciUnsafe)
	}
	switch r.verifyPublishedHead(ctx, s.HeadSHA) {
	case gateEnded:
		return conflictAction{stop: true, outcome: r.ended}, nil
	case gateCanceled:
		return conflictAction{stop: true, outcome: monitorCanceled}, nil
	case gateClean:
	default:
		return handoff(ciUnsafe)
	}
	if co.HeadSHA == s.HeadSHA {
		if b.Attempts == maxCIAttempts {
			return handoff(ciExhausted)
		}
		logger.Warn("CI coder produced no commit", "attempt", b.Attempts)
		return conflictAction{}, nil
	}
	if runErr != nil || resp == nil || resp.Status != "success" || (deref(resp.Branch) != "" && deref(resp.Branch) != r.branch) {
		return handoff(ciUnsafe)
	}
	checked, failedCheck, err := r.checkCIFix(ctx, logger, b.Attempts, s, co.HeadSHA, client, f)
	if err != nil {
		if errors.Is(err, errCIObsolete) && !errors.Is(err, errCoderHandoff) && ctx.Err() == nil {
			logger.Info("the CI repair is no longer needed; withholding the CI fix, whose commits stay on the local branch, and not spending its attempt",
				"branch", r.branch, "local_head", co.HeadSHA, "attempts", unreserved.Attempts, "err", err)
			return conflictAction{}, unreserved.save(path)
		}
		return r.ciChecksWithheld(ctx, logger, failedCheck, err, handoff)
	}
	if client != nil {
		current, err := client.StillFailed(ctx, r.repo, s, f)
		if err != nil || !current {
			return handoff(ciUnsafe)
		}
	}
	if review {
		if err = draft(ctx, r.repo, r.prURL); err != nil {
			return handoff(ciUnsafe)
		}
		r.draft, r.returnedToDraft = true, true
		traceFrom(ctx).phase(store.RepairDraft, s.HeadSHA)
	}
	switch r.pushResolution(ctx, logger, s.HeadSHA, checked) {
	case gateEnded:
		return conflictAction{stop: true, outcome: r.ended}, nil
	case gateCanceled:
		return conflictAction{stop: true, outcome: monitorCanceled}, nil
	case gateRepaired:
	default:
		return handoff(ciUnsafe)
	}
	r.head = checked
	return reviewRepair(ctx, logger, r, review, func() *reviewLoop {
		loop := newLoop()
		if loop != nil && r.expectedHead == checked {
			loop.afterCI(logger, s.HeadSHA, checked, f)
		}
		return loop
	}), nil
}
