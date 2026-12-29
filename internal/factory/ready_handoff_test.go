package factory

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/store"
)

func TestReadyTransferReusesSlotAcrossOrdinaryAndResumedWork(t *testing.T) {
	for _, resumed := range []bool{false, true} {
		name := "ordinary"
		if resumed {
			name = "resume"
		}
		t.Run(name, func(t *testing.T) {
			f := newResumePoolTest(t, 1)
			p := f.p
			p.MaxOpenIssuePRs = 2
			p.Merged = make(map[int]int)
			second := make(chan struct{})
			merged := make(chan struct{})
			retired := make(chan struct{})
			firstRead := make(chan struct{})
			p.FetchIssues = func(_ context.Context, exclude map[int]bool, _ int) ([]github.Issue, error) {
				select {
				case <-firstRead:
				default:
					close(firstRead)
				}
				if exclude[97] {
					return []github.Issue{{Number: 98}}, nil
				}
				if !resumed {
					return []github.Issue{{Number: 97, ReopenCount: 2}}, nil
				}
				return nil, nil
			}
			first := func(ctx context.Context, slot int) WorkResult {
				h := readypr.FromContext(ctx)
				if slot != 1 || h == nil {
					t.Error("missing slot or handoff")
					return WorkFailed
				}
				h.PR = readypr.Identify("O/R", 116)
				if !h.Accept(h.PR) {
					return WorkFailed
				}
				h.Monitor = &testReadyMonitor{
					observe: func(context.Context) readypr.Observation {
						select {
						case <-merged:
							return readypr.Observation{Terminal: readypr.Merged}
						default:
							return readypr.Observation{After: time.Millisecond}
						}
					},
					finish: func(readypr.Outcome) { close(retired) },
				}
				return WorkTransferred
			}
			p.Work = func(ctx context.Context, slot int, issue github.Issue, _ func(string)) WorkResult {
				if issue.Number == 97 {
					return first(ctx, slot)
				}
				if issue.Number != 98 || slot != 1 {
					t.Errorf("second assignment = %d in slot %d", issue.Number, slot)
				}
				close(second)
				<-ctx.Done()
				return WorkCanceled
			}
			p.Resume.Prepare = func(context.Context, store.ResumeRequest) (ResumeWork, error) {
				return testResumeWork(97, func(ctx context.Context, slot int, _ bool) WorkResult { return first(ctx, slot) }), nil
			}
			done := f.start(t)
			waitDone(t, firstRead)
			if resumed {
				wantResumeReply(f.ctx, t, f.submit(t, 116), store.ResumeAccepted)
			}
			waitDone(t, second)
			close(merged)
			waitDone(t, retired)
			f.stop()
			waitDone(t, done)
			if count, ok := p.Merged[97]; !ok || count != 2 || len(p.Merged) != 1 {
				t.Fatalf("merged after slot reuse = %v", p.Merged)
			}
		})
	}
}

func TestReadyCleanupQuarantinesSlotAndDrainsPool(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sibling := make(chan struct{})
	drained := make(chan struct{})
	quarantined := make(chan struct{})
	p := newTestPool(&fakeGitHub{issues: []int{1, 2, 3}}, 2, false, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) WorkResult {
		switch issue.Number {
		case 1:
			select {
			case <-sibling:
			case <-ctx.Done():
				return WorkCanceled
			}
			readypr.FromContext(ctx).Quarantine(errors.New("checkout removal failed"))
			return WorkFailed
		case 2:
			close(sibling)
			<-ctx.Done()
			select {
			case <-quarantined:
			default:
				t.Error("pool canceled sibling work before reporting quarantine")
			}
			close(drained)
		default:
			t.Error("dispatched after cleanup failure")
		}
		return WorkCanceled
	})
	p.MaxOpenIssuePRs = 2
	p.OnSlotQuarantine = func() { close(quarantined) }
	log, _ := capturePool(p)
	res := p.Run(ctx)
	if ctx.Err() != nil || !res.Failed || !strings.Contains(logText(log), "checkout removal failed") {
		t.Fatalf("shutdown = %+v, log = %s", res, logText(log))
	}
	select {
	case <-drained:
	default:
		t.Fatal("pool returned before the sibling stopped")
	}
}
