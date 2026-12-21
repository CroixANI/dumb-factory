package factory

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"dumb-factory/internal/store"
)

const (
	resumePollInterval  = time.Second
	maxResumePreflights = 32
)

// ResumeOptions wires the continuous owner's mailbox to read-only eligibility
// checks and to the delivery registry. All hooks are set before Run.
type ResumeOptions struct {
	Owner   *store.RepoLock
	Watched func(store.ResumeRequest) bool
	Prepare func(context.Context, store.ResumeRequest) (ResumeWork, error)
}

// ResumeWork describes a verified candidate. Reserve claims its PR in the
// same registry used by merge monitors. Release relinquishes that claim on
// canceled admission or after Run returns.
type ResumeWork struct {
	Issue       int
	ReopenCount int
	Reserve     func() bool
	Release     func()
	Run         func(ctx context.Context, slot int, replyLost bool) WorkResult
}

type resumePreflight struct {
	admission *store.ResumeAdmission
	work      ResumeWork
	err       error
}

// startResume returns a channel closed after admission has stopped and all
// preflights have returned. It uses the pool context directly for reservation
// and worker lifetime, so parent cancellation is visible at admission.
func (p *Pool) startResume(ctx context.Context, logger *slog.Logger, slots *slotClaims, doneCh chan<- workerDone) <-chan struct{} {
	if p.Once || p.Resume == nil || ctx.Err() != nil {
		return nil
	}
	mailbox, err := p.Resume.Owner.StartResumeMailbox()
	if err != nil {
		logger.Warn("could not start resume mailbox")
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(resumePollInterval)
		defer ticker.Stop()
		p.pollResume(ctx, logger, mailbox, ticker.C, slots, doneCh)
	}()
	return done
}

// pollResume stays responsive to new requests while preflights read GitHub.
// Pending reads own neither a slot nor a delivery claim. Cancellation
// withdraws the generation before waiting for those reads to stop.
func (p *Pool) pollResume(ctx context.Context, logger *slog.Logger, mailbox *store.ResumeMailbox, ticks <-chan time.Time,
	slots *slotClaims, doneCh chan<- workerDone,
) {
	var reads sync.WaitGroup
	defer func() {
		if err := mailbox.Close(); err != nil {
			logger.Warn("could not withdraw resume mailbox")
		}
		reads.Wait()
	}()
	pending := make(map[int]bool)
	results := make(chan resumePreflight, maxResumePreflights)
	scanWarned := false
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case prepared := <-results:
			delete(pending, prepared.admission.Request().PR)
			p.resolveResume(ctx, logger, slots, doneCh, prepared, false)
		case <-ticks:
			admissions, err := mailbox.Scan(ctx)
			if err != nil {
				if !scanWarned && ctx.Err() == nil {
					logger.Warn("could not scan resume mailbox")
				}
				scanWarned = true
				continue
			}
			scanWarned = false
			for _, a := range admissions {
				req := a.Request()
				ready, _, _ := p.dispatchReady()
				if !ready || !slots.canResume() || p.Resume.Watched(req) ||
					pending[req.PR] || len(pending) >= maxResumePreflights {
					p.resolveResume(ctx, logger, slots, doneCh, resumePreflight{admission: a}, true)
					continue
				}
				pending[req.PR] = true
				reads.Add(1)
				go func(a *store.ResumeAdmission, req store.ResumeRequest) {
					defer reads.Done()
					readCtx, cancel := context.WithDeadline(ctx, req.Deadline)
					defer cancel()
					work, err := p.Resume.Prepare(readCtx, req)
					results <- resumePreflight{admission: a, work: work, err: err}
				}(a, req)
			}
		}
	}
}

func (p *Pool) resolveResume(ctx context.Context, logger *slog.Logger, slots *slotClaims, doneCh chan<- workerDone, prepared resumePreflight, busy bool) {
	req := prepared.admission.Request()
	w := prepared.work
	var slot int
	slots.mu.Lock()
	disposition, err := prepared.admission.Resolve(ctx, func() store.ResumeDisposition {
		ready, _, _ := p.dispatchReady()
		free := slots.available(w.Issue)
		switch {
		case busy || !ready || free == 0 || p.Resume.Watched(req):
			return store.ResumeBusy
		case prepared.err != nil || w.Issue <= 0 || w.Reserve == nil || w.Release == nil || w.Run == nil:
			return store.ResumeRefused
		case ctx.Err() != nil || !time.Now().Before(req.Deadline):
			return store.ResumeRefused
		case !w.Reserve():
			return store.ResumeBusy
		}
		// The PR acquisition may itself have contended on the registry.
		// Recheck before committing the slot and acknowledging the request.
		if ctx.Err() != nil || !time.Now().Before(req.Deadline) {
			w.Release()
			return store.ResumeRefused
		}
		slot = free
		slots.reserve(w.Issue, slot)
		return store.ResumeAccepted
	})
	slots.mu.Unlock()
	if disposition == store.ResumeAccepted {
		// Resolve may have reserved the slot even when the acknowledgement
		// could not be written. Run the reserved worker exactly once.
		go func() {
			result := w.Run(ctx, slot, err != nil)
			w.Release()
			doneCh <- workerDone{slot: slot, issue: w.Issue, reopenCount: w.ReopenCount, result: result}
		}()
	}
	if err != nil || disposition != store.ResumeAccepted {
		logger.Debug("resume admission ended", "request_id", req.ID, "pr", req.PR, "head", req.ObservedSHA,
			"disposition", disposition, "reason", resumeAdmissionReason(disposition, err))
	}
}

func resumeAdmissionReason(disposition store.ResumeDisposition, err error) string {
	switch {
	case disposition != "" && err != nil:
		return "reply-write-failed"
	case err != nil:
		return "request-unavailable"
	default:
		return string(disposition)
	}
}
