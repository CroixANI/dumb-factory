package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/shutdown"
)

const (
	minMonitorRetry        = 10 * time.Second
	previousHeadRetryLimit = 7 * time.Second
)

var (
	previousHeadRetryDelays = [...]time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
	errPreviousPRHead       = errors.New("PR still reports the previously published head")
)

type PROutcome = readypr.Outcome

const (
	PRMerged   = readypr.Merged
	PRClosed   = readypr.Closed
	PRCanceled = readypr.Canceled
)

type monitorOutcome int

const (
	monitorMerged monitorOutcome = iota
	monitorClosed
	monitorCanceled
	monitorEscalated
	monitorHandoff
	monitorTransferred
)

func (o monitorOutcome) String() string {
	switch o {
	case monitorMerged:
		return "merged"
	case monitorClosed:
		return "closed"
	case monitorCanceled:
		return "canceled"
	case monitorEscalated:
		return "escalated"
	case monitorHandoff:
		return "handoff"
	case monitorTransferred:
		return "transferred"
	}
	return fmt.Sprintf("monitorOutcome(%d)", int(o))
}

func (o monitorOutcome) toPROutcome() PROutcome {
	switch o {
	case monitorMerged:
		return PRMerged
	case monitorCanceled:
		return PRCanceled
	}
	return PRClosed
}

func endedPR(err error) (monitorOutcome, bool) {
	var state *github.PRNotOpenError
	if errors.As(err, &state) {
		switch strings.ToUpper(state.State) {
		case "MERGED":
			return monitorMerged, true
		case "CLOSED":
			return monitorClosed, true
		}
	}
	return 0, false
}

type conflictAction struct {
	stop     bool
	outcome  monitorOutcome
	escalate escalationReason
	head     string
}

type heldTransfer int

const (
	heldTransferRefused heldTransfer = iota
	heldTransferRetry
	heldTransferDone
)

type mergeMonitor struct {
	mergeObserver
	onCI         ciHandler
	logger       *slog.Logger
	checkoutHead func(ctx context.Context) (string, error)
	branchHead   func(ctx context.Context, repo, branch string) (string, error)
	onConflict   func(ctx context.Context, snap github.PRSnapshot) conflictAction
	onHold       func(snap github.PRSnapshot) heldTransfer
	report       func(ctx context.Context, snap github.PRSnapshot, head string, reason escalationReason) bool
	sleep        func(ctx context.Context, d time.Duration) error
}

func (m *mergeMonitor) log() *slog.Logger {
	if m.logger == nil {
		return slog.Default()
	}
	return m.logger
}

func (m *mergeMonitor) run(ctx context.Context) monitorOutcome {
	readypr.ReportWatch(ctx, readypr.WatchUnknown)
	defer readypr.ReportWatch(ctx, readypr.Unwatched)
	logger := m.log().With("pr_url", m.prURL)
	sleep := m.sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	pausedLogged := false
	confirmTerminal := false

	for {
		observation := m.read(ctx)
		snap := observation.snapshot
		wait := observation.after
		transfer := heldTransferRefused
		switch observation.kind {
		case observedUnknown, observedClean, observedConflict:
			if confirmTerminal {
				logger.Warn("could not confirm terminal PR state after conflict repair", "state", snap.State)
				return monitorEscalated
			}
			if m.state.externalHead == "" && m.state.expectedHead == "" && m.matchesBranch(snap) {
				m.state.expectedHead = snap.HeadSHA
			}
			if m.onHold != nil && m.matchesLiveSource(snap) && holdState(snap) == readypr.HoldPresent {
				transfer = m.onHold(snap)
			}
			if transfer == heldTransferDone {
				logger.Info("PR is a Draft or waits for a person; watching it without a slot")
				return monitorTransferred
			}
		}
		switch observation.kind {
		case observedInvalid:
			logger.Warn("PR identity changed or could not be verified; stopping monitoring", "err", observation.err)
			return monitorEscalated
		case observedMerged:
			logger.Info("PR merged")
			return monitorMerged
		case observedClosed:
			logger.Warn("PR closed without merging")
			return monitorClosed
		case observedCanceled:
			logger.Info("stopped waiting for PR merge", "reason", ctx.Err())
			return monitorCanceled
		case observedPrevious:
			logger.Info("PR still reports previous head after push; retrying", "previous_sha", snap.HeadSHA, "delay", wait)
		case observedReadError:
			if errors.Is(observation.err, errPreviousPRHead) {
				logger.Warn("could not confirm the pushed PR head", "expected", m.state.expectedHead)
				return monitorEscalated
			}
			logger.Warn("failed to read PR state; retrying", "err", observation.err, "wait", wait)
		case observedUnknown:
			logger.Info("PR mergeability not known yet; retrying", "mergeable", snap.Mergeable, "wait", wait)
		case observedClean:
			wait = m.delay(false)
			pausedLogged = false
			if snap.HeadSHA != "" && m.state.expectedHead != "" && !strings.EqualFold(snap.HeadSHA, m.state.expectedHead) {
				logger.Info("PR head changed outside dumb-factory", "expected", m.state.expectedHead, "current", snap.HeadSHA)
			}
			if m.onCI != nil && !m.updateSettling() && m.state.externalHead == "" && m.state.isExpectedHead(snap.HeadSHA) && m.matchesLiveSource(snap) && !AutomationHeld(snap) && snap.DraftKnown && !snap.IsDraft {
				action, ciErr := m.onCI(ctx, snap, m.state)
				if ciErr != nil {
					logger.Warn("CI recovery deferred", "err", ciErr)
				}
				if action.stop {
					if action.escalate != "" && m.report != nil && ctx.Err() == nil {
						m.report(ctx, snap, m.state.expectedHead, action.escalate)
					}
					return action.outcome
				}
				if action.head != "" {
					m.state.recordPush(snap.HeadSHA, action.head)
				}
				traceFrom(ctx).waitAfterRepair(m.state.currentHead())
			}
			if m.updateBehind(ctx, snap) {
				wait = m.delay(true)
			}
			logger.Info("waiting for PR merge", "state", snap.State, "mergeable", snap.Mergeable,
				"merge_state", snap.MergeStateStatus, "poll", wait.String())
		case observedConflict:
			if transfer == heldTransferRetry {
				wait = m.delay(false)
				break
			}
			if m.state.externalHead != "" || AutomationHeld(snap) {
				if m.state.externalHead != "" && m.canEscalateExternalHead(ctx, snap) {
					if ctx.Err() != nil {
						return monitorCanceled
					}
					if m.report != nil && !m.state.externalHeadReported {
						m.state.externalHeadReported = m.report(ctx, snap, snap.HeadSHA, conflictUnsafe)
					}
					return monitorEscalated
				}
				wait = m.delay(false)
				if !pausedLogged {
					logger.Info("PR conflicts with main but automation is on hold; not repairing")
					pausedLogged = true
				}
				break
			}
			if m.updateSettling() {
				wait = m.delay(true)
				break
			}
			if action, done := m.conflict(ctx, logger, snap); done {
				if m.validateSnapshot != nil && (action.outcome == monitorMerged || action.outcome == monitorClosed) {
					confirmTerminal = true
					continue
				}
				if action.escalate != "" && m.report != nil && ctx.Err() == nil {
					m.report(ctx, snap, m.state.expectedHead, action.escalate)
				}
				return action.outcome
			}
			wait = m.delay(true)
		}
		if shutdown.SchedulingStopped(ctx) || wait > 0 && scheduledSleep(ctx, sleep, wait) != nil {
			logger.Info("stopped waiting for PR merge", "reason", shutdown.WaitErr(ctx))
			return monitorCanceled
		}
	}
}

func (m *mergeMonitor) canEscalateExternalHead(ctx context.Context, snap github.PRSnapshot) bool {
	if m.state.isPreviousHead(snap.HeadSHA) || !m.matchesLiveSource(snap) {
		return false
	}
	if snap.HasLabel(needsHumanReviewLabel) || (snap.HasLabel(automationStoppedLabel) && !m.state.externalHeadReported) {
		return false
	}
	_, eligible := readyRepairLabels(snap)
	return eligible && (!m.state.isExpectedHead(snap.HeadSHA) || confirmsBranchHead(ctx, m.branchHead, m.repo, snap))
}

func (m *mergeMonitor) conflict(ctx context.Context, logger *slog.Logger, snap github.PRSnapshot) (conflictAction, bool) {
	logger = logger.With("head", snap.HeadSHA)
	if !m.matchesBranch(snap) {
		logger.Error("conflicting PR no longer matches the factory branch; not repairing",
			"head_branch", snap.HeadRefName, "base", snap.BaseRefName, "same_repo", snap.SameRepo)
		return conflictAction{stop: true, outcome: monitorEscalated, escalate: conflictUnsafe}, true
	}
	if expected := m.state.expectedHead; !strings.EqualFold(snap.HeadSHA, expected) {
		logger.Error("conflicting PR head changed outside dumb-factory; not repairing", "expected", expected)
		return conflictAction{stop: true, outcome: monitorEscalated, escalate: conflictUnsafe}, true
	}
	if m.checkoutHead != nil {
		head, err := m.checkoutHead(ctx)
		if ctx.Err() != nil {
			return conflictAction{stop: true, outcome: monitorCanceled}, true
		}
		if err != nil || !strings.EqualFold(head, m.state.expectedHead) {
			logger.Error("checkout does not match the factory head of the conflicting PR",
				"expected", m.state.expectedHead, "local_head", head, "err", err)
			return conflictAction{stop: true, outcome: monitorEscalated, escalate: conflictUnsafe}, true
		}
	}
	if m.onConflict == nil {
		logger.Warn("PR conflicts with main; no repair configured")
		return conflictAction{}, false
	}
	action := m.onConflict(ctx, snap)
	if !action.stop && ctx.Err() != nil {
		return conflictAction{stop: true, outcome: monitorCanceled}, true
	}
	if action.head != "" {
		m.state.recordPush(snap.HeadSHA, action.head)
	}
	if !action.stop {
		traceFrom(ctx).waitAfterRepair(m.state.currentHead())
	}
	return action, action.stop
}

type prRepairState struct {
	repairs      int
	expectedHead string
	previousHead string
	update       branchUpdate

	externalHead         string
	externalHeadBranch   string
	externalHeadReported bool
}

func (s *prRepairState) recordPush(previous, head string) {
	if !strings.EqualFold(head, s.expectedHead) {
		s.previousHead, s.expectedHead = previous, head
	}
}

func (s *prRepairState) confirmHead(head string) {
	if s.isExpectedHead(head) {
		s.previousHead = ""
	}
}

func (s *prRepairState) currentHead() string {
	if s == nil {
		return ""
	}
	return s.expectedHead
}

func (s *prRepairState) isExpectedHead(head string) bool {
	return s.expectedHead != "" && strings.EqualFold(head, s.expectedHead)
}

func (s *prRepairState) isPreviousHead(head string) bool {
	return s.previousHead != "" && strings.EqualFold(head, s.previousHead)
}

func (s *prRepairState) previousSnapshotDelay(snap github.PRSnapshot, attempt int, retryPrevious func(github.PRSnapshot) bool) (time.Duration, error) {
	if snap.IsMerged() || snap.IsClosed() || !s.isPreviousHead(snap.HeadSHA) || !retryPrevious(snap) {
		return 0, nil
	}
	if attempt >= len(previousHeadRetryDelays) {
		return 0, errPreviousPRHead
	}
	return previousHeadRetryDelays[attempt], nil
}

func (s *prRepairState) readSnapshot(ctx context.Context, logger *slog.Logger, sleep func(context.Context, time.Duration) error,
	retryPrevious func(github.PRSnapshot) bool, read func(context.Context) (github.PRSnapshot, error),
) (github.PRSnapshot, error) {
	for attempt := 0; ; attempt++ {
		snap, err := read(ctx)
		if err != nil || ctx.Err() != nil {
			return snap, err
		}
		delay, err := s.previousSnapshotDelay(snap, attempt, retryPrevious)
		if delay == 0 {
			return snap, err
		}
		logger.Info("PR still reports previous head after push; retrying", "previous_sha", s.previousHead, "expected_sha", s.expectedHead, "delay", delay)
		if err := sleep(ctx, delay); err != nil {
			return github.PRSnapshot{}, err
		}
	}
}

type prRegistry struct {
	mu      sync.Mutex
	entries map[string]*prRegistryEntry
}

type prRegistryEntry struct {
	active bool
	state  prRepairState
}

func newPRRegistry() *prRegistry { return &prRegistry{entries: map[string]*prRegistryEntry{}} }

func registryKey(prURL string) string {
	if repo, n, err := github.ParsePRURL(prURL); err == nil {
		return strings.ToLower(repo) + "#" + fmt.Sprint(n)
	}
	return ""
}

func (r *prRegistry) acquire(prURL string) *prRepairState {
	key := registryKey(prURL)
	if key == "" {
		return nil
	}
	if r == nil {
		return &prRepairState{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.entries[key]
	if entry == nil {
		entry = &prRegistryEntry{}
		r.entries[key] = entry
	}
	if entry.active {
		return nil
	}
	entry.active = true
	return &entry.state
}

func (r *prRegistry) release(prURL string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := registryKey(prURL)
	if entry := r.entries[key]; entry != nil {
		if entry.state == (prRepairState{}) {
			delete(r.entries, key)
		} else {
			entry.active = false
		}
	}
}

func (r *prRegistry) watched(prURL string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.entries[registryKey(prURL)]
	return entry != nil && entry.active
}
