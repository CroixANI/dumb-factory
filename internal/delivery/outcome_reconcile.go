package delivery

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

const (
	outcomeRecheck = 10 * time.Minute
	outcomeBatch   = 10
)

type OutcomeLedger interface {
	UnresolvedDeliveries() []store.UnresolvedDelivery
	SettleCycle(cycleID string, e store.DeliveryEvidence) bool
}

type PRSnapshotFunc func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error)

type OutcomeReconciler struct {
	repo     string
	ledger   OutcomeLedger
	snapshot PRSnapshotFunc
	now      func() time.Time
	logger   *slog.Logger
	recheck  time.Duration
	batch    int
	budget   *RequestBudget

	mu      sync.Mutex
	checked map[string]time.Time
	backoff time.Time
}

type OutcomeReport struct {
	Checked int
	Settled int
	Failed  bool
}

func NewOutcomeReconciler(repo string, ledger OutcomeLedger, snapshot PRSnapshotFunc, now func() time.Time, logger *slog.Logger) *OutcomeReconciler {
	if now == nil {
		now = time.Now
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &OutcomeReconciler{
		repo: repo, ledger: ledger, snapshot: snapshot, now: now, logger: logger,
		recheck: outcomeRecheck, batch: outcomeBatch, checked: map[string]time.Time{},
	}
}

func (o *OutcomeReconciler) ShareBudget(b *RequestBudget) *OutcomeReconciler {
	o.budget = b
	return o
}

func (o *OutcomeReconciler) Reconcile(ctx context.Context) OutcomeReport {
	var rep OutcomeReport
	if o == nil || o.ledger == nil || o.snapshot == nil {
		return rep
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.now()
	if now.Before(o.backoff) {
		return rep
	}
	for _, c := range o.due(now) {
		if ctx.Err() != nil || rep.Checked >= o.batch || !o.budget.Take(now) {
			break
		}
		rep.Checked++
		o.checked[prKey(c.PRURL)] = now
		snap, err := o.snapshot(ctx, o.repo, c.PRURL)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			rep.Failed = true
			o.backoff = now.Add(o.recheck)
			if errors.Is(err, github.ErrRateLimited) {
				o.backoff = maxTime(o.backoff, o.budget.RateLimited(now))
			}
			o.logger.Warn("delivery reconciliation deferred: PR lookup failed",
				"cycle_id", c.CycleID, "pr_url", c.PRURL, "retry_after", o.backoff.UTC().Format(time.RFC3339), "err", err)
			break
		}
		o.budget.Succeeded()
		ev, ok := terminalEvidence(snap, c.PRURL)
		if !ok {
			continue
		}
		if !o.ledger.SettleCycle(c.CycleID, ev) {
			o.logger.Warn("telemetry: dropped reconciled delivery", "cycle_id", c.CycleID, "pr_url", c.PRURL)
			continue
		}
		rep.Settled++
		o.logger.Info("reconciled delivery outcome", "cycle_id", c.CycleID, "pr_url", c.PRURL,
			"outcome", string(ev.Kind), "at", ev.At.UTC().Format(time.RFC3339))
	}
	return rep
}

func (o *OutcomeReconciler) due(now time.Time) []store.UnresolvedDelivery {
	claims := map[string]int{}
	var eligible []store.UnresolvedDelivery
	for _, c := range o.ledger.UnresolvedDeliveries() {
		if c.Repository != "" && !strings.EqualFold(c.Repository, o.repo) {
			continue
		}
		if _, _, err := github.ParsePRURL(c.PRURL); err != nil {
			continue
		}
		claims[prKey(c.PRURL)]++
		eligible = append(eligible, c)
	}
	for pr := range o.checked {
		if claims[pr] == 0 {
			delete(o.checked, pr)
		}
	}
	var out []store.UnresolvedDelivery
	for _, c := range eligible {
		key := prKey(c.PRURL)
		last, seen := o.checked[key]
		if claims[key] > 1 || seen && now.Sub(last) < o.recheck {
			continue
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := o.checked[prKey(out[i].PRURL)], o.checked[prKey(out[j].PRURL)]
		if !a.Equal(b) {
			return a.Before(b)
		}
		return out[i].CycleID < out[j].CycleID
	})
	return out
}

func terminalEvidence(snap github.PRSnapshot, prURL string) (store.DeliveryEvidence, bool) {
	if !snap.URLVerified || !store.SamePR(snap.URL, prURL) {
		return store.DeliveryEvidence{}, false
	}
	switch {
	case snap.IsMerged():
		if snap.MergedAt.IsZero() {
			return store.DeliveryEvidence{}, false
		}
		return store.DeliveryEvidence{Kind: store.DeliveryMerged, At: snap.MergedAt.UTC(), PRURL: prURL, HeadSHA: snap.HeadSHA}, true
	case snap.IsClosed():
		if snap.ClosedAt.IsZero() {
			return store.DeliveryEvidence{}, false
		}
		return store.DeliveryEvidence{Kind: store.DeliveryClosed, At: snap.ClosedAt.UTC(), PRURL: prURL}, true
	}
	return store.DeliveryEvidence{}, false
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func prKey(prURL string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(prURL), "/"))
}
