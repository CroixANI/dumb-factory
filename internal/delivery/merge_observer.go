package delivery

import (
	"context"
	"errors"
	"strings"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/store"
)

type observationKind int

const (
	observedReadError observationKind = iota
	observedInvalid
	observedPrevious
	observedCanceled
	observedMerged
	observedClosed
	observedUnknown
	observedClean
	observedConflict
)

type mergeObservation struct {
	kind     observationKind
	snapshot github.PRSnapshot
	after    time.Duration
	err      error
}

type mergeObserver struct {
	repo, prURL, branch   string
	state                 *prRepairState
	snapshot              func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error)
	validateSnapshot      func(github.PRSnapshot) error
	poll, minRetry, retry time.Duration
	previousReads         int
	updates               *branchUpdater
	tele                  *Telemetry
	updatable             func(github.PRSnapshot) bool
	claimed               func(context.Context, github.PRSnapshot) error
}

func (m *mergeObserver) delay(retry bool) time.Duration {
	minimum := m.minRetry
	if minimum <= 0 {
		minimum = minMonitorRetry
	}
	poll := max(minimum, m.poll)
	if !retry {
		m.retry = 0
		return poll
	}
	if m.retry == 0 {
		m.retry = minimum
	}
	wait := m.retry
	m.retry += min(wait, poll-wait)
	return wait
}

func (m *mergeObserver) read(ctx context.Context) mergeObservation {
	if ctx.Err() != nil {
		return mergeObservation{kind: observedCanceled}
	}
	snap, err := m.snapshot(ctx, m.repo, m.prURL)
	if err == nil && ctx.Err() == nil {
		var delay time.Duration
		delay, err = m.state.previousSnapshotDelay(snap, m.previousReads, m.retryPrevious)
		if delay != 0 {
			reportWatchSnapshot(ctx, snap)
			m.previousReads++
			return mergeObservation{kind: observedPrevious, snapshot: snap, after: delay}
		}
		if err == nil {
			err = m.settleUpdate(ctx, snap)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return mergeObservation{kind: observedCanceled}
		}
		if !errors.Is(err, errPreviousPRHead) {
			m.previousReads = 0
		}
		return mergeObservation{kind: observedReadError, snapshot: snap, err: err, after: m.delay(true)}
	}
	m.previousReads = 0
	if m.validateSnapshot != nil {
		if err := m.validateSnapshot(snap); err != nil {
			if ctx.Err() != nil {
				return mergeObservation{kind: observedCanceled}
			}
			return mergeObservation{kind: observedInvalid, snapshot: snap, err: err, after: m.delay(true)}
		}
	}
	reportWatchSnapshot(ctx, snap)
	o := mergeObservation{snapshot: snap}
	switch {
	case snap.IsMerged():
		o.kind = observedMerged
		traceFrom(ctx).observeMerge(snap)
	case snap.IsClosed():
		o.kind = observedClosed
	case ctx.Err() != nil:
		o.kind = observedCanceled
	default:
		if m.state.previousHead != "" && m.matchesLiveSource(snap) {
			m.state.confirmHead(snap.HeadSHA)
		}
		switch {
		case !snap.MergeableKnown():
			o.kind, o.after = observedUnknown, m.delay(true)
		case snap.Conflicting():
			o.kind = observedConflict
		default:
			o.kind = observedClean
		}
	}
	return o
}

func reportWatchSnapshot(ctx context.Context, snap github.PRSnapshot) {
	switch {
	case snap.IsClosed() || snap.IsMerged():
		readypr.ReportWatch(ctx, readypr.Unwatched)
	case !snap.DraftKnown:
		readypr.ReportWatch(ctx, readypr.WatchUnknown)
	case snap.IsDraft:
		traceFrom(ctx).phase(store.DraftObserved, snap.HeadSHA)
		readypr.ReportWatch(ctx, readypr.WatchDraft)
	default:
		traceFrom(ctx).phase(store.ReadyObserved, snap.HeadSHA)
		readypr.ReportWatch(ctx, readypr.WatchReady)
	}
}

func (m *mergeObserver) retryPrevious(snap github.PRSnapshot) bool {
	return m.state.externalHead == "" && m.matchesBranch(snap) && !AutomationHeld(snap)
}

func (m *mergeObserver) matchesBranch(snap github.PRSnapshot) bool {
	return snap.SameRepo && snap.HeadRefName == m.branch && snap.BaseRefName == "main"
}

func (m *mergeObserver) matchesLiveSource(snap github.PRSnapshot) bool {
	branch := m.branch
	if m.state.externalHeadBranch != "" {
		branch = m.state.externalHeadBranch
	}
	repo, number, err := github.ParsePRURL(m.prURL)
	return err == nil && strings.EqualFold(repo, m.repo) && matchesLivePRSource(m.repo, number, branch, snap)
}

type readyPRObserver struct {
	mergeObserver
	pr           publishedPR
	ciStatus     func(context.Context, string, github.PRSnapshot) (github.CIStatus, error)
	conflictHead string
}

type readyPRObservation struct {
	snapshot github.PRSnapshot
	terminal PROutcome
	clean    bool
	conflict bool
	failed   *github.FailedRunAttempt
	ci       github.CIStatus
	after    time.Duration
	err      error

	hold        readypr.Hold
	provisional bool
}

func (w *issueWorker) readyObserver(pr publishedPR, state *prRepairState, client *github.Client, issue int) *readyPRObserver {
	observer := newReadyPRObserver(pr, state, w.poll, client)
	observer.minRetry = w.minRetry
	return observer.updateWith(w.updates, client.VerifyPRIssueClaim, issue)
}

func newReadyPRObserver(pr publishedPR, state *prRepairState, poll time.Duration, client *github.Client) *readyPRObserver {
	return &readyPRObserver{
		mergeObserver: mergeObserver{
			repo: pr.repo, prURL: pr.url, branch: pr.branch, poll: poll, state: state,
			snapshot: client.FetchPRSnapshot, validateSnapshot: pr.verifyIdentity,
		},
		pr: pr, ciStatus: client.CIStatus,
	}
}

func (m *readyPRObserver) updateWith(updates *branchUpdater, claim claimReader, issue int) *readyPRObserver {
	m.updates = updates
	m.updatable = func(snap github.PRSnapshot) bool { return m.pr.admit(snap, snap.HeadSHA) == nil }
	m.claimed = func(ctx context.Context, snap github.PRSnapshot) error {
		return verifyRepairClaim(ctx, claim, m.repo, issue, snap)
	}
	return m
}

func (m *readyPRObserver) observe(ctx context.Context) readyPRObservation {
	merge := m.read(ctx)
	snap := merge.snapshot
	result := readyPRObservation{snapshot: snap, after: merge.after, err: merge.err}
	previousConflict := m.conflictHead
	m.conflictHead = ""
	switch merge.kind {
	case observedPrevious, observedUnknown:
		result.provisional, result.hold = true, holdState(snap)
	case observedCanceled:
		result.terminal = PRCanceled
	case observedMerged:
		result.terminal = PRMerged
	case observedClosed:
		result.terminal = PRClosed
	case observedClean, observedConflict:
		result.hold = holdState(snap)
		if m.state.externalHead != "" || snap.IsDraft || AutomationHeld(snap) {
			result.after = m.delay(false)
			return result
		}
		if err := m.pr.admit(snap, m.state.expectedHead); err != nil {
			result.err, result.after = err, m.delay(true)
			return result
		}
		settling := m.updateSettling()
		result.clean = merge.kind == observedClean
		if merge.kind == observedConflict {
			result.conflict = !settling && strings.EqualFold(previousConflict, snap.HeadSHA)
			result.provisional = !settling && !result.conflict
			m.conflictHead = snap.HeadSHA
		}
		result.ci, result.err = m.ciStatus(ctx, m.repo, snap)
		if !settling {
			result.failed = result.ci.Failed
		}
		if ctx.Err() != nil {
			return readyPRObservation{terminal: PRCanceled}
		}
		result.after = m.delay(result.err != nil || merge.kind == observedConflict && !result.conflict)
	}
	return result
}

func holdState(snap github.PRSnapshot) readypr.Hold {
	switch {
	case snap.DraftKnown && snap.IsDraft || AutomationHeld(snap):
		return readypr.HoldPresent
	case !snap.DraftKnown || !snap.LabelsComplete:
		return readypr.HoldUnknown
	}
	return readypr.HoldAbsent
}
