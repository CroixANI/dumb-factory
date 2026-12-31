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
	Refusal     store.ResumeReason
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
	admission := prepared.admission
	req := admission.Request()
	w := prepared.work
	decline := func(disposition store.ResumeDisposition, code, detail string) store.ResumeDisposition {
		admission.Reason = store.ResumeReason{Code: code, Detail: detail}
		return disposition
	}
	var owner claimOwner
	var slot int
	slots.mu.Lock()
	disposition, err := admission.Resolve(ctx, func() store.ResumeDisposition {
		ready, _, _ := p.dispatchReady()
		free := slots.available(w.Issue)
		switch {
		case p.Resume.Watched(req):
			return decline(store.ResumeBusy, "busy", "the factory already works on this pull request")
		case !ready:
			return decline(store.ResumeBusy, "busy", "the factory does not start new work now")
		case free == 0:
			return decline(store.ResumeBusy, "busy", "no slot is free or the issue is already claimed")
		case busy:
			return decline(store.ResumeBusy, "busy", "the factory cannot take another resume request now")
		case prepared.err != nil && w.Refusal.Code != "":
			return decline(store.ResumeRefused, w.Refusal.Code, w.Refusal.Detail)
		case prepared.err != nil:
			return decline(store.ResumeRefused, "operational-failure", prepared.err.Error())
		case w.Issue <= 0 || w.Reserve == nil || w.Release == nil || w.Run == nil:
			return decline(store.ResumeRefused, "operational-failure", "the preflight returned no work to run")
		case resumeAdmissionEnded(ctx, sched, req):
			return decline(store.ResumeRefused, "deadline", resumeAdmissionEndedDetail)
		case !w.Reserve():
			return decline(store.ResumeBusy, "busy", "the factory already works on this pull request")
		}
		if resumeAdmissionEnded(ctx, sched, req) {
			w.Release()
			return decline(store.ResumeRefused, "deadline", resumeAdmissionEndedDetail)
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
		reason := admission.Reason
		if reason.Code == "" {
			reason.Code = resumeAdmissionReason(disposition)
		}
		ended := []any{"request_id", req.ID, "pr", req.PR, "head", req.ObservedSHA,
			"disposition", disposition, "reason", reason.Code, "detail", reason.Detail}
		if err != nil {
			ended = append(ended, "err", err)
		}
		logger.Info("resume admission ended", ended...)
	}
}

const resumeAdmissionEndedDetail = "the factory is stopping or the admission deadline passed"

func resumeAdmissionEnded(ctx, sched context.Context, req store.ResumeRequest) bool {
	return schedulingEnded(ctx, sched) || !time.Now().Before(req.Deadline)
}

func resumeAdmissionReason(disposition store.ResumeDisposition) string {
	if disposition != "" {
		return "reply-write-failed"
	}
	return "request-unavailable"
}
