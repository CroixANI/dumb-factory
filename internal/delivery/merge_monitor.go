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
)

// minMonitorRetry is the first retry delay after a failed or inconclusive
// mergeability read. It doubles up to the poll interval.
const minMonitorRetry = 10 * time.Second

var (
	previousHeadRetryDelays = [...]time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
	errPreviousPRHead       = errors.New("PR still reports the previously published head")
)

// PROutcome describes how a PR merge wait terminated.
type PROutcome string

const (
	// PRMerged indicates the pull request was merged.
	PRMerged PROutcome = "merged"
	// PRClosed indicates the pull request was closed without merging.
	PRClosed PROutcome = "closed"
	// PRCanceled indicates waiting was canceled via context.
	PRCanceled PROutcome = "canceled"
)

// monitorOutcome is the terminal state of a mergeMonitor.
type monitorOutcome int

const (
	// monitorMerged means the PR was merged.
	monitorMerged monitorOutcome = iota
	// monitorClosed means the PR was closed without merge.
	monitorClosed
	// monitorCanceled means ctx was canceled.
	monitorCanceled
	// monitorEscalated means automated conflict handling stopped and asked
	// for a human; the PR stays open.
	monitorEscalated
	// monitorHandoff means a repeated review reached its round limit and the
	// Draft was handed off to a human as a normal outcome.
	monitorHandoff
)

// String returns a human-readable name for the outcome.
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
	}
	return fmt.Sprintf("monitorOutcome(%d)", int(o))
}

// toPROutcome maps a monitor outcome to the PROutcome used by callers
// that only distinguish merged, closed and canceled.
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

// conflictAction is a conflict handler's decision.
type conflictAction struct {
	// stop ends monitoring with outcome.
	stop    bool
	outcome monitorOutcome
	// escalate, when non-empty with stop, asks the monitor to report the
	// reason on the PR and label it.
	escalate escalationReason
	// head is the new factory head after a pushed repair ("" = unchanged).
	head string
}

// mergeMonitor polls one factory PR until it is merged or closed, checking
// state, head, base and mergeability together. Merged and closed are
// handled first; unknown mergeability and failed reads are retried with
// bounded backoff and never start a repair. A conflict on a PR the factory
// still owns at the expected head is passed to onConflict; explicit human
// handoffs pause repair. A recorded external head change can be escalated
// once a fresh snapshot confirms an eligible conflict.
type mergeMonitor struct {
	onCI   ciHandler
	repo   string
	prURL  string
	branch string
	poll   time.Duration
	logger *slog.Logger
	// minRetry is the first retry delay; zero uses minMonitorRetry.
	minRetry time.Duration

	// state belongs to this monitor's PR owner for the duration of the wait.
	state *prRepairState
	// checkoutHead verifies the retained issue worktree before conflict work.
	// Archive monitors have no retained worktree.
	checkoutHead func(ctx context.Context) (string, error)
	// snapshot reads the PR (github.FetchPRSnapshot).
	snapshot   func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error)
	branchHead func(ctx context.Context, repo, branch string) (string, error)
	// validateSnapshot checks workflow-specific identity before accepting
	// a state transition or acting on a snapshot.
	validateSnapshot func(snap github.PRSnapshot) error
	// onConflict handles a GitHub-reported conflict. Nil only logs.
	onConflict func(ctx context.Context, snap github.PRSnapshot) conflictAction
	// report attempts escalation at head and reports whether a write was attempted.
	report func(ctx context.Context, snap github.PRSnapshot, head string, reason escalationReason) bool
	// sleep waits d or until ctx is done; defaults to sleepCtx.
	sleep func(ctx context.Context, d time.Duration) error
}

func (m *mergeMonitor) log() *slog.Logger {
	if m.logger == nil {
		return slog.Default()
	}
	return m.logger
}

// run monitors the PR until a terminal outcome.
func (m *mergeMonitor) run(ctx context.Context) monitorOutcome {
	logger := m.log().With("pr_url", m.prURL)
	sleep := m.sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	minRetry := m.minRetry
	if minRetry <= 0 {
		minRetry = minMonitorRetry
	}
	poll := m.poll
	if poll < minRetry {
		poll = minRetry
	}
	retry := minRetry
	backoff := func() time.Duration {
		d := retry
		retry *= 2
		if retry > poll {
			retry = poll
		}
		return d
	}
	retryPrevious := func(snap github.PRSnapshot) bool {
		return m.state.externalHead == "" && m.matchesBranch(snap) && !automationHeld(snap)
	}
	pausedLogged := false
	confirmTerminal := false

	for {
		if ctx.Err() != nil {
			logger.Info("stopped waiting for PR merge", "reason", ctx.Err())
			return monitorCanceled
		}
		wait := poll
		snap, err := m.state.readSnapshot(ctx, logger, sleep, retryPrevious, func(ctx context.Context) (github.PRSnapshot, error) {
			return m.snapshot(ctx, m.repo, m.prURL)
		})
		if err == nil && m.validateSnapshot != nil {
			if err := m.validateSnapshot(snap); err != nil {
				logger.Warn("PR identity changed or could not be verified; stopping monitoring", "err", err)
				return monitorEscalated
			}
		}
		switch {
		case err == nil && snap.IsMerged():
			logger.Info("PR merged")
			return monitorMerged
		case err == nil && snap.IsClosed():
			logger.Warn("PR closed without merging")
			return monitorClosed
		case ctx.Err() != nil:
			continue
		case confirmTerminal && err == nil:
			logger.Warn("could not confirm terminal PR state after conflict repair", "state", snap.State)
			return monitorEscalated
		}
		if err == nil && m.state.previousHead != "" && m.matchesLiveSource(snap) {
			m.state.confirmHead(snap.HeadSHA)
		}
		if err == nil && m.state.externalHead == "" && m.state.expectedHead == "" && m.matchesBranch(snap) {
			m.state.expectedHead = snap.HeadSHA
		}
		switch {
		case errors.Is(err, errPreviousPRHead):
			logger.Warn("could not confirm the pushed PR head", "expected", m.state.expectedHead)
			return monitorEscalated
		case err != nil:
			wait = backoff()
			logger.Warn("failed to read PR state; retrying", "err", err, "wait", wait.String())
		case !snap.MergeableKnown():
			wait = backoff()
			logger.Info("PR mergeability not known yet; retrying", "mergeable", snap.Mergeable, "wait", wait.String())
		case !snap.Conflicting():
			retry = minRetry
			pausedLogged = false
			if snap.HeadSHA != "" && m.state.expectedHead != "" && !strings.EqualFold(snap.HeadSHA, m.state.expectedHead) {
				logger.Info("PR head changed outside dumb-factory", "expected", m.state.expectedHead, "current", snap.HeadSHA)
			}
			if m.onCI != nil && m.state.externalHead == "" && m.state.isExpectedHead(snap.HeadSHA) && m.matchesLiveSource(snap) && !automationHeld(snap) && snap.DraftKnown && !snap.IsDraft {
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
			}
			logger.Info("waiting for PR merge", "state", snap.State, "mergeable", snap.Mergeable,
				"merge_state", snap.MergeStateStatus, "poll", poll.String())
		case m.state.externalHead != "" || automationHeld(snap):
			if m.state.externalHead != "" && m.canEscalateExternalHead(ctx, snap) {
				if ctx.Err() != nil {
					return monitorCanceled
				}
				if m.report != nil && !m.state.externalHeadReported {
					m.state.externalHeadReported = m.report(ctx, snap, snap.HeadSHA, conflictUnsafe)
				}
				return monitorEscalated
			}
			retry = minRetry
			if !pausedLogged {
				logger.Info("PR conflicts with main but automation is on hold; not repairing")
				pausedLogged = true
			}
		default:
			if action, done := m.conflict(ctx, logger, snap); done {
				if m.validateSnapshot != nil && (action.outcome == monitorMerged || action.outcome == monitorClosed) {
					// The repair may have stopped on a terminal state during
					// a quota pause. Confirm it through the monitor's validator.
					confirmTerminal = true
					continue
				}
				if action.escalate != "" && m.report != nil && ctx.Err() == nil {
					m.report(ctx, snap, m.state.expectedHead, action.escalate)
				}
				return action.outcome
			}
			// GitHub recomputes mergeability after a push and may report a
			// stale conflict meanwhile: re-read with backoff.
			wait = backoff()
		}
		if wait > 0 && sleep(ctx, wait) != nil {
			logger.Info("stopped waiting for PR merge", "reason", ctx.Err())
			return monitorCanceled
		}
	}
}

func (m *mergeMonitor) matchesBranch(snap github.PRSnapshot) bool {
	return snap.SameRepo && snap.HeadRefName == m.branch && snap.BaseRefName == "main"
}

func (m *mergeMonitor) matchesLiveSource(snap github.PRSnapshot) bool {
	branch := m.branch
	if m.state.externalHeadBranch != "" {
		branch = m.state.externalHeadBranch
	}
	repo, number, err := github.ParsePRURL(m.prURL)
	return err == nil && strings.EqualFold(repo, m.repo) && matchesLivePRSource(m.repo, number, branch, snap)
}

func (m *mergeMonitor) canEscalateExternalHead(ctx context.Context, snap github.PRSnapshot) bool {
	if m.state.isPreviousHead(snap.HeadSHA) || !m.matchesLiveSource(snap) {
		return false
	}
	// An earlier report may have added the operational stop itself.
	if snap.HasLabel(needsHumanReviewLabel) || (snap.HasLabel(automationStoppedLabel) && !m.state.externalHeadReported) {
		return false
	}
	_, eligible := readyRepairLabels(snap)
	return eligible && (!m.state.isExpectedHead(snap.HeadSHA) || confirmsBranchHead(ctx, m.branchHead, m.repo, snap))
}

// conflict verifies ownership and the expected head, then delegates to
// onConflict. It reports done=true with the final action when monitoring
// must stop.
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
	return action, action.stop
}

// prRepairState follows the PR across worktrees and owners. Only the current
// owner accesses it. A known expected head advances on a successful factory
// push. Review rounds and technical retries have their own limits.
type prRepairState struct {
	repairs      int
	expectedHead string
	previousHead string

	// Idle reconciliation retains the first external head it observed.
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

func (s *prRepairState) isExpectedHead(head string) bool {
	return s.expectedHead != "" && strings.EqualFold(head, s.expectedHead)
}

func (s *prRepairState) isPreviousHead(head string) bool {
	return s.previousHead != "" && strings.EqualFold(head, s.previousHead)
}

// readSnapshot retries propagation lag on an eligible previous head. Callers
// confirm the new head separately once they have verified its source.
func (s *prRepairState) readSnapshot(ctx context.Context, logger *slog.Logger, sleep func(context.Context, time.Duration) error,
	retryPrevious func(github.PRSnapshot) bool, read func(context.Context) (github.PRSnapshot, error),
) (github.PRSnapshot, error) {
	for attempt := 0; ; attempt++ {
		snap, err := read(ctx)
		if err != nil || snap.IsMerged() || snap.IsClosed() || ctx.Err() != nil ||
			!s.isPreviousHead(snap.HeadSHA) || !retryPrevious(snap) {
			return snap, err
		}
		if attempt == len(previousHeadRetryDelays) {
			return snap, errPreviousPRHead
		}
		delay := previousHeadRetryDelays[attempt]
		logger.Info("PR still reports previous head after push; retrying", "previous_sha", s.previousHead, "expected_sha", s.expectedHead, "delay", delay)
		if err := sleep(ctx, delay); err != nil {
			return github.PRSnapshot{}, err
		}
	}
}

// prRegistry transfers exclusive ownership of repair state across workflows.
// Entries live for the process so a PR can be picked up again after release.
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

// acquire lends the state to one owner until release. It returns nil for an
// invalid URL or if the PR is already watched.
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

// release relinquishes the PR. The caller must stop accessing its state.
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

// watched reports whether prURL is currently watched.
func (r *prRegistry) watched(prURL string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.entries[registryKey(prURL)]
	return entry != nil && entry.active
}
