package factory

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"dumb-factory/internal/readypr"
	"dumb-factory/internal/store"
)

const (
	resumePollInterval  = time.Second
	maxResumePreflights = 32
)

type ResumeOptions struct {
	Owner   *store.RepoLock
	Watched func(store.ResumeRequest) bool
	Prepare func(context.Context, store.ResumeRequest) (ResumeWork, error)
}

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

func (p *Pool) startResume(ctx, sched context.Context, logger *slog.Logger, slots *slotClaims, doneCh chan<- claimCompletion) <-chan struct{} {
	if p.Once || p.Resume == nil || schedulingEnded(ctx, sched) {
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
		p.pollResume(ctx, sched, logger, mailbox, ticker.C, slots, doneCh)
	}()
	return done
}

func (p *Pool) pollResume(ctx, sched context.Context, logger *slog.Logger, mailbox *store.ResumeMailbox, ticks <-chan time.Time,
	slots *slotClaims, doneCh chan<- claimCompletion,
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
	for !schedulingEnded(ctx, sched) {
		select {
		case <-ctx.Done():
			return
		case <-sched.Done():
			return
		case prepared := <-results:
			delete(pending, prepared.admission.Request().PR)
			p.resolveResume(ctx, sched, logger, slots, doneCh, prepared, false)
		case <-ticks:
			admissions, err := mailbox.Scan(sched)
			if err != nil {
				if !scanWarned && sched.Err() == nil {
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
					p.resolveResume(ctx, sched, logger, slots, doneCh, resumePreflight{admission: a}, true)
					continue
				}
				pending[req.PR] = true
				reads.Add(1)
				go func(a *store.ResumeAdmission, req store.ResumeRequest) {
					defer reads.Done()
					readCtx, cancel := context.WithDeadline(sched, req.Deadline)
					defer cancel()
					work, err := p.Resume.Prepare(readCtx, req)
					results <- resumePreflight{admission: a, work: work, err: err}
				}(a, req)
			}
		}
	}
}

func (p *Pool) resolveResume(ctx, sched context.Context, logger *slog.Logger, slots *slotClaims, doneCh chan<- claimCompletion, prepared resumePreflight, busy bool) {
	req := prepared.admission.Request()
	w := prepared.work
	var owner claimOwner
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
		case schedulingEnded(ctx, sched) || !time.Now().Before(req.Deadline):
			return store.ResumeRefused
		case !w.Reserve():
			return store.ResumeBusy
		}
		if schedulingEnded(ctx, sched) || !time.Now().Before(req.Deadline) {
			w.Release()
			return store.ResumeRefused
		}
		slot = free
		owner = slots.reserve(w.Issue, slot, w.ReopenCount, false, readypr.Identify(req.Repository, req.PR))
		return store.ResumeAccepted
	})
	slots.mu.Unlock()
	if disposition == store.ResumeAccepted {
		go func() {
			slots.runWorker(ctx, owner, doneCh, func(ctx context.Context) WorkResult {
				defer w.Release()
				return w.Run(ctx, slot, err != nil)
			})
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
