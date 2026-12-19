package release

import (
	"context"
	"errors"
	"testing"
	"time"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/github"
)

// lostCloseResponse makes closeMilestone record the write, apply it on
// GitHub and then fail as if the response was lost. readback serves every
// getMilestone call made after that write. It is nil when the fake reader
// should be removed instead.
type lostCloseResponse struct {
	closes    int
	postReads int
	syncs     int // origin/main refreshes seen when the write was made
	issues    int // Milestone issue listings seen when the write was made
}

func installLostClose(f *fakeLifecycle, m *Reconciler, readback func(ctx context.Context, n int) (github.MilestoneInfo, error)) *lostCloseResponse {
	c := &lostCloseResponse{}
	reader := m.ops.getMilestone
	applied := false
	m.ops.closeMilestone = func(_ context.Context, n int) error {
		c.closes++
		f.closedMilestones = append(f.closedMilestones, n)
		c.syncs, c.issues = f.syncs, f.issuesCalls
		applied = true
		if readback == nil {
			m.ops.getMilestone = nil
		}
		return errors.New("close milestone: response lost")
	}
	if readback != nil {
		m.ops.getMilestone = func(ctx context.Context, n int) (github.MilestoneInfo, error) {
			if !applied {
				return reader(ctx, n)
			}
			c.postReads++
			return readback(ctx, n)
		}
	}
	return c
}

func closedMilestoneInfo() github.MilestoneInfo {
	ms := completeMilestone()
	ms.State = "closed"
	return ms
}

func TestMilestoneCloseErrorAfterAppliedWriteIsConfirmedOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		archive bool
	}{
		{name: "no archive"},
		{name: "after merged archive", archive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeLifecycle{
				milestones: []github.MilestoneInfo{completeMilestone()},
				existing:   map[string]bool{"lifecycle-auto": true},
				archiveURL: "https://github.com/o/r/pull/50",
				outcome:    delivery.PRMerged,
			}
			m := f.manager(t, false, true, tc.archive)
			c := installLostClose(f, m, func(context.Context, int) (github.MilestoneInfo, error) {
				return closedMilestoneInfo(), nil
			})

			if got := m.Reconcile(context.Background()); got != (IdleResult{Changed: true}) {
				t.Fatalf("Reconcile = %+v, want an ordinary change without failure", got)
			}
			if c.closes != 1 || c.postReads != 1 {
				t.Errorf("close writes = %d, reads after the write = %d, want 1 and 1", c.closes, c.postReads)
			}
			if len(m.cooldowns) != 0 {
				t.Errorf("cooldowns = %v, want none", m.cooldowns)
			}
			wantArchives := 0
			if tc.archive {
				wantArchives = 1
			}
			if f.archiveRuns != wantArchives || len(f.waited) != wantArchives {
				t.Errorf("archive runs = %d, waits = %d, want %d each", f.archiveRuns, len(f.waited), wantArchives)
			}
			if f.syncs != c.syncs || f.issuesCalls != c.issues {
				t.Errorf("origin/main refreshes %d→%d, issue listings %d→%d: nothing may follow the write",
					c.syncs, f.syncs, c.issues, f.issuesCalls)
			}

			// The next pass sees no open Milestone and writes nothing more.
			f.milestones = nil
			if got := m.Reconcile(context.Background()); got != (IdleResult{}) {
				t.Errorf("next pass = %+v, want idle", got)
			}
			if c.closes != 1 {
				t.Errorf("close writes after next pass = %d, want 1", c.closes)
			}
		})
	}
}

func TestMilestoneCloseErrorWithoutConfirmedPostconditionKeepsFailure(t *testing.T) {
	boom := errors.New("read failed")
	for _, tc := range []struct {
		name      string
		readback  func(context.Context, int) (github.MilestoneInfo, error) // nil removes the reader
		wantReads int
	}{
		{"still open", func(context.Context, int) (github.MilestoneInfo, error) {
			return completeMilestone(), nil
		}, 1},
		{"unknown state", func(context.Context, int) (github.MilestoneInfo, error) {
			ms := closedMilestoneInfo()
			ms.State = "archived"
			return ms, nil
		}, 1},
		{"empty state", func(context.Context, int) (github.MilestoneInfo, error) {
			ms := closedMilestoneInfo()
			ms.State = ""
			return ms, nil
		}, 1},
		{"other number", func(context.Context, int) (github.MilestoneInfo, error) {
			ms := closedMilestoneInfo()
			ms.Number++
			return ms, nil
		}, 1},
		{"renamed", func(context.Context, int) (github.MilestoneInfo, error) {
			ms := closedMilestoneInfo()
			ms.Title = testMilestoneTitle + "-renamed"
			return ms, nil
		}, 1},
		{"empty title", func(context.Context, int) (github.MilestoneInfo, error) {
			ms := closedMilestoneInfo()
			ms.Title = ""
			return ms, nil
		}, 1},
		{"zero identity", func(context.Context, int) (github.MilestoneInfo, error) {
			return github.MilestoneInfo{State: "closed"}, nil
		}, 1},
		{"read failed", func(context.Context, int) (github.MilestoneInfo, error) {
			return github.MilestoneInfo{}, boom
		}, 1},
		{"reader absent", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeLifecycle{milestones: []github.MilestoneInfo{completeMilestone()}}
			m := f.manager(t, false, true, false)
			c := installLostClose(f, m, tc.readback)

			if got := m.Reconcile(context.Background()); got != (IdleResult{Failed: true}) {
				t.Fatalf("Reconcile = %+v, want the unchanged failure", got)
			}
			if c.closes != 1 || c.postReads != tc.wantReads {
				t.Errorf("close writes = %d, reads after the write = %d, want 1 and %d", c.closes, c.postReads, tc.wantReads)
			}
			if want := m.clock().Add(m.poll); !m.cooldowns[2].Equal(want) {
				t.Errorf("cooldown = %v, want %v", m.cooldowns[2], want)
			}

			// During the cooldown nothing is read or written.
			m.ops.getMilestone = nil
			if got := m.Reconcile(context.Background()); got != (IdleResult{}) {
				t.Errorf("pass during cooldown = %+v, want idle", got)
			}
			if c.closes != 1 {
				t.Errorf("close writes during cooldown = %d, want 1", c.closes)
			}
		})
	}
}

func TestMilestoneCloseErrorCancellation(t *testing.T) {
	closedWhenRead := func(context.Context, int) (github.MilestoneInfo, error) {
		return closedMilestoneInfo(), nil
	}
	for _, tc := range []struct {
		name      string
		setup     func(cancel context.CancelFunc, m *Reconciler, c *lostCloseResponse)
		wantReads int
	}{
		{
			name: "before the read",
			setup: func(cancel context.CancelFunc, m *Reconciler, _ *lostCloseResponse) {
				closeMilestone := m.ops.closeMilestone
				m.ops.closeMilestone = func(ctx context.Context, n int) error {
					err := closeMilestone(ctx, n)
					cancel()
					return err
				}
			},
		},
		{
			name: "during the read with a closed result",
			setup: func(cancel context.CancelFunc, m *Reconciler, c *lostCloseResponse) {
				getMilestone := m.ops.getMilestone
				m.ops.getMilestone = func(ctx context.Context, n int) (github.MilestoneInfo, error) {
					ms, err := getMilestone(ctx, n)
					if c.closes > 0 {
						cancel()
					}
					return ms, err
				}
			},
			wantReads: 1,
		},
		{
			name: "during the read with an error",
			setup: func(cancel context.CancelFunc, m *Reconciler, c *lostCloseResponse) {
				getMilestone := m.ops.getMilestone
				m.ops.getMilestone = func(ctx context.Context, n int) (github.MilestoneInfo, error) {
					ms, err := getMilestone(ctx, n)
					if c.closes == 0 {
						return ms, err
					}
					cancel()
					return github.MilestoneInfo{}, ctx.Err()
				}
			},
			wantReads: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f := &fakeLifecycle{milestones: []github.MilestoneInfo{completeMilestone()}}
			m := f.manager(t, false, true, false)
			c := installLostClose(f, m, closedWhenRead)
			tc.setup(cancel, m, c)

			if got := m.Reconcile(ctx); got != (IdleResult{}) {
				t.Errorf("Reconcile = %+v, want a silent stop", got)
			}
			if c.closes != 1 || c.postReads != tc.wantReads {
				t.Errorf("close writes = %d, reads after the write = %d, want 1 and %d", c.closes, c.postReads, tc.wantReads)
			}
			if len(m.cooldowns) != 0 {
				t.Errorf("cooldowns = %v, want none", m.cooldowns)
			}
		})
	}
}

func TestMilestoneCloseSuccessDoesNotRereadOrCooldown(t *testing.T) {
	f := &fakeLifecycle{milestones: []github.MilestoneInfo{completeMilestone()}}
	m := f.manager(t, false, true, false)
	reads := 0
	getMilestone := m.ops.getMilestone
	m.ops.getMilestone = func(ctx context.Context, n int) (github.MilestoneInfo, error) {
		reads++
		return getMilestone(ctx, n)
	}
	m.now = func() time.Time { return time.Unix(1000, 0) }

	if got := m.Reconcile(context.Background()); got != (IdleResult{Changed: true}) {
		t.Fatalf("Reconcile = %+v, want a change", got)
	}
	if reads != 1 || len(m.cooldowns) != 0 || len(f.closedMilestones) != 1 {
		t.Errorf("reads = %d, cooldowns = %v, closes = %v: a clean close needs only the pre-close read",
			reads, m.cooldowns, f.closedMilestones)
	}
}
