package release

import (
	"context"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/github"
)

type retryClock struct {
	now time.Time
}

func (c *retryClock) install(m *Reconciler) {
	c.now = time.Unix(1000, 0)
	m.now = func() time.Time { return c.now }
}

func (c *retryClock) delay(t *testing.T, m *Reconciler, number int) time.Duration {
	t.Helper()
	until, ok := m.cooldowns[number]
	if !ok {
		t.Fatalf("milestone %d has no pending delay", number)
	}
	return until.Sub(c.now)
}

func (c *retryClock) expire(m *Reconciler, number int) {
	c.now = m.cooldowns[number]
}

func failingArchive(t *testing.T, poll time.Duration) (*fakeLifecycle, *Reconciler, *retryClock) {
	t.Helper()
	f := &fakeLifecycle{
		milestones: []github.MilestoneInfo{completeMilestone()},
		existing:   map[string]bool{"lifecycle-auto": true},
		archiveErr: errors.New("archive not authorized"),
	}
	m := f.manager(t, false, true, true)
	m.poll = poll
	clock := &retryClock{}
	clock.install(m)
	return f, m, clock
}

func secondMilestone() github.MilestoneInfo {
	ms := completeMilestone()
	ms.Number = 3
	ms.Title = "release/0.0.4"
	ms.Description = ""
	return ms
}

func failClosing(f *fakeLifecycle, m *Reconciler, failing map[int]bool) {
	m.ops.closeMilestone = func(_ context.Context, n int) error {
		f.closedMilestones = append(f.closedMilestones, n)
		if failing[n] {
			return errors.New("close milestone: forbidden")
		}
		return nil
	}
}

func TestMilestoneRetryDelaySchedule(t *testing.T) {
	for _, tc := range []struct {
		name     string
		poll     time.Duration
		failures int
		want     time.Duration
	}{
		{"first failure", 30 * time.Second, 1, 30 * time.Second},
		{"second failure", 30 * time.Second, 2, time.Minute},
		{"seventh failure", 30 * time.Second, 7, 32 * time.Minute},
		{"capped", 30 * time.Second, 8, time.Hour},
		{"exact cap", 15 * time.Minute, 3, time.Hour},
		{"below cap", 25 * time.Minute, 2, 50 * time.Minute},
		{"overshoot capped", 25 * time.Minute, 3, time.Hour},
		{"largest count", time.Nanosecond, math.MaxInt, time.Hour},
		{"poll above cap", 2 * time.Hour, 5, 2 * time.Hour},
		{"poll at cap", time.Hour, 5, time.Hour},
		{"zero poll", 0, 3, 0},
		{"negative poll", -time.Second, 100, -time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := milestoneRetryDelay(tc.poll, tc.failures); got != tc.want {
				t.Errorf("milestoneRetryDelay(%v, %d) = %v, want %v", tc.poll, tc.failures, got, tc.want)
			}
		})
	}
}

func TestMilestoneRetryDelayGrowsWithConsecutiveArchiveFailures(t *testing.T) {
	f, m, clock := failingArchive(t, 30*time.Second)
	want := []time.Duration{
		30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute,
		8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour,
	}
	for i, delay := range want {
		if got := m.Reconcile(context.Background()); got != (IdleResult{Failed: true}) {
			t.Fatalf("attempt %d: Reconcile = %+v, want failure", i+1, got)
		}
		if f.archiveRuns != i+1 {
			t.Fatalf("attempt %d: archive runs = %d", i+1, f.archiveRuns)
		}
		if got := clock.delay(t, m, 2); got != delay {
			t.Errorf("attempt %d: delay = %v, want %v", i+1, got, delay)
		}
		if m.failures[2] != i+1 {
			t.Errorf("attempt %d: consecutive failures = %d", i+1, m.failures[2])
		}
		clock.now = m.cooldowns[2].Add(-time.Nanosecond)
		if got := m.Reconcile(context.Background()); got != (IdleResult{}) || f.archiveRuns != i+1 {
			t.Fatalf("attempt %d: pass before the delay ended = %+v with %d archive runs", i+1, got, f.archiveRuns)
		}
		clock.expire(m, 2)
	}
}

func TestMilestoneRetryDelaySurvivesHundredFailures(t *testing.T) {
	f, m, clock := failingArchive(t, time.Nanosecond)
	for i := 1; i <= 100; i++ {
		m.Reconcile(context.Background())
		delay := clock.delay(t, m, 2)
		if delay <= 0 || delay > time.Hour {
			t.Fatalf("failure %d: delay = %v, want within (0, 1h]", i, delay)
		}
		clock.expire(m, 2)
	}
	if f.archiveRuns != 100 || m.failures[2] != 100 {
		t.Errorf("archive runs = %d, failures = %d, want 100 each", f.archiveRuns, m.failures[2])
	}
	m.Reconcile(context.Background())
	if got := clock.delay(t, m, 2); got != time.Hour {
		t.Errorf("delay after 101 failures = %v, want 1h", got)
	}
}

func TestMilestoneRetryDelayKeepsLongPollInterval(t *testing.T) {
	_, m, clock := failingArchive(t, 90*time.Minute)
	for i := 1; i <= 4; i++ {
		m.Reconcile(context.Background())
		if got := clock.delay(t, m, 2); got != 90*time.Minute {
			t.Errorf("failure %d: delay = %v, want the poll interval", i, got)
		}
		clock.expire(m, 2)
	}
}

func TestMilestoneRetryDelayResetsAfterFactoryClosure(t *testing.T) {
	f, m, clock := failingArchive(t, time.Minute)
	for i := 0; i < 3; i++ {
		m.Reconcile(context.Background())
		clock.expire(m, 2)
	}
	if m.failures[2] != 3 {
		t.Fatalf("failures = %d, want 3", m.failures[2])
	}

	f.archiveErr = nil
	f.archiveURL = "https://github.com/o/r/pull/50"
	f.outcome = delivery.PRMerged
	if got := m.Reconcile(context.Background()); got != (IdleResult{Changed: true}) {
		t.Fatalf("Reconcile = %+v, want closure", got)
	}
	if len(m.failures) != 0 || len(m.cooldowns) != 0 {
		t.Errorf("after closure: failures = %v, cooldowns = %v, want none", m.failures, m.cooldowns)
	}

	f.existing = map[string]bool{"lifecycle-auto": true}
	f.archiveErr = errors.New("archive not authorized")
	m.Reconcile(context.Background())
	if got := clock.delay(t, m, 2); got != m.poll || m.failures[2] != 1 {
		t.Errorf("after reopening: delay = %v, failures = %d, want the poll interval and 1", got, m.failures[2])
	}
}

func TestMilestoneRetryDelayResetsAfterConfirmedLostClosure(t *testing.T) {
	f := &fakeLifecycle{milestones: []github.MilestoneInfo{completeMilestone()}}
	m := f.manager(t, false, true, false)
	clock := &retryClock{}
	clock.install(m)
	failClosing(f, m, map[int]bool{2: true})
	for i := 0; i < 2; i++ {
		m.Reconcile(context.Background())
		clock.expire(m, 2)
	}
	if m.failures[2] != 2 {
		t.Fatalf("failures = %d, want 2", m.failures[2])
	}

	installLostClose(f, m, func(context.Context, int) (github.MilestoneInfo, error) {
		return closedMilestoneInfo(), nil
	})
	if got := m.Reconcile(context.Background()); got != (IdleResult{Changed: true}) {
		t.Fatalf("Reconcile = %+v, want a confirmed closure", got)
	}
	if len(m.failures) != 0 || len(m.cooldowns) != 0 {
		t.Errorf("failures = %v, cooldowns = %v, want none", m.failures, m.cooldowns)
	}
}

func TestMilestoneRetryDelayResetsWhenListingOmitsMilestone(t *testing.T) {
	for _, name := range []string{"closed by hand", "renamed away", "deleted"} {
		t.Run(name, func(t *testing.T) {
			f, m, clock := failingArchive(t, time.Minute)
			for i := 0; i < 4; i++ {
				m.Reconcile(context.Background())
				clock.expire(m, 2)
			}
			m.Reconcile(context.Background())
			if got := clock.delay(t, m, 2); got != 16*time.Minute {
				t.Fatalf("delay = %v, want 16m", got)
			}

			listed := f.milestones
			f.milestones = nil
			if got := m.Reconcile(context.Background()); got != (IdleResult{}) {
				t.Errorf("Reconcile = %+v, want idle", got)
			}
			if len(m.failures) != 0 || len(m.cooldowns) != 0 {
				t.Errorf("failures = %v, cooldowns = %v, want none", m.failures, m.cooldowns)
			}

			f.milestones = listed
			runs := f.archiveRuns
			m.Reconcile(context.Background())
			if f.archiveRuns != runs+1 {
				t.Errorf("archive runs = %d, want an immediate attempt", f.archiveRuns)
			}
			if got := clock.delay(t, m, 2); got != m.poll || m.failures[2] != 1 {
				t.Errorf("delay = %v, failures = %d, want the poll interval and 1", got, m.failures[2])
			}
		})
	}
}

func TestMilestoneRetryStateSurvivesListingFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cancel bool
		want   IdleResult
	}{
		{name: "error", want: IdleResult{Failed: true}},
		{name: "canceled", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, m, clock := failingArchive(t, time.Minute)
			for i := 0; i < 3; i++ {
				m.Reconcile(context.Background())
				clock.expire(m, 2)
			}
			m.Reconcile(context.Background())
			failures := map[int]int{2: m.failures[2]}
			cooldowns := map[int]time.Time{2: m.cooldowns[2]}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			m.ops.listMilestones = func(context.Context) ([]github.MilestoneInfo, error) {
				if tc.cancel {
					cancel()
					return nil, ctx.Err()
				}
				return nil, errors.New("list milestones: bad gateway")
			}
			if got := m.Reconcile(ctx); got != tc.want {
				t.Errorf("Reconcile = %+v, want %+v", got, tc.want)
			}
			if !reflect.DeepEqual(m.failures, failures) || !reflect.DeepEqual(m.cooldowns, cooldowns) {
				t.Errorf("failures = %v, cooldowns = %v, want %v and %v", m.failures, m.cooldowns, failures, cooldowns)
			}
			if f.archiveRuns != 4 {
				t.Errorf("archive runs = %d, want 4", f.archiveRuns)
			}
		})
	}
}

func TestMilestoneRetryDelayGrowsWhenClosureFailsAfterMergedArchive(t *testing.T) {
	f := &fakeLifecycle{
		milestones: []github.MilestoneInfo{completeMilestone()},
		existing:   map[string]bool{"lifecycle-auto": true},
		archiveURL: "https://github.com/o/r/pull/50",
		outcome:    delivery.PRMerged,
	}
	m := f.manager(t, false, true, true)
	clock := &retryClock{}
	clock.install(m)
	failClosing(f, m, map[int]bool{2: true})

	if got := m.Reconcile(context.Background()); got != (IdleResult{Failed: true}) {
		t.Fatalf("Reconcile = %+v, want failure", got)
	}
	if f.archiveRuns != 1 || len(f.waited) != 1 {
		t.Fatalf("archive runs = %d, waits = %d, want a merged archive", f.archiveRuns, len(f.waited))
	}
	if got := clock.delay(t, m, 2); got != m.poll || m.failures[2] != 1 {
		t.Errorf("delay = %v, failures = %d, want the poll interval and 1", got, m.failures[2])
	}

	clock.expire(m, 2)
	if got := m.Reconcile(context.Background()); got != (IdleResult{Failed: true}) {
		t.Fatalf("second Reconcile = %+v, want failure", got)
	}
	if got := clock.delay(t, m, 2); got != 2*m.poll || m.failures[2] != 2 {
		t.Errorf("delay = %v, failures = %d, want twice the poll interval and 2", got, m.failures[2])
	}
	if !reflect.DeepEqual(f.closedMilestones, []int{2, 2}) {
		t.Errorf("close attempts = %v, want two", f.closedMilestones)
	}
}

func TestMilestoneRetryDelaysAreIndependent(t *testing.T) {
	f := &fakeLifecycle{milestones: []github.MilestoneInfo{completeMilestone(), secondMilestone()}}
	m := f.manager(t, false, true, false)
	clock := &retryClock{}
	clock.install(m)
	failing := map[int]bool{2: true}
	failClosing(f, m, failing)

	for i := 0; i < 3; i++ {
		m.Reconcile(context.Background())
		clock.expire(m, 2)
	}
	if m.failures[2] != 3 {
		t.Fatalf("failures of #2 = %d, want 3", m.failures[2])
	}
	if _, ok := m.failures[3]; ok {
		t.Errorf("milestone #3 recorded failures: %v", m.failures)
	}

	failing[3] = true
	m.Reconcile(context.Background())
	if got := clock.delay(t, m, 3); got != m.poll || m.failures[3] != 1 {
		t.Errorf("#3 delay = %v, failures = %d, want the poll interval and 1", got, m.failures[3])
	}
	if got := clock.delay(t, m, 2); got != 8*m.poll || m.failures[2] != 4 {
		t.Errorf("#2 delay = %v, failures = %d, want 8 poll intervals and 4", got, m.failures[2])
	}

	clock.expire(m, 3)
	failing[3] = false
	if got := m.Reconcile(context.Background()); got != (IdleResult{Changed: true}) {
		t.Fatalf("Reconcile = %+v, want #3 closed", got)
	}
	if _, ok := m.failures[3]; ok {
		t.Errorf("#3 failures kept after closure: %v", m.failures)
	}
	if m.failures[2] != 4 {
		t.Errorf("#2 failures = %d, want 4", m.failures[2])
	}
}

func TestMilestoneRetryCountIgnoresCancellationAndIneligibility(t *testing.T) {
	f, m, clock := failingArchive(t, time.Minute)
	m.Reconcile(context.Background())
	clock.expire(m, 2)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onArchive = func(ctx context.Context, _ delivery.ArchiveResumeFunc) (github.ArchivePR, error) {
		cancel()
		return github.ArchivePR{}, ctx.Err()
	}
	if got := m.Reconcile(ctx); got != (IdleResult{}) {
		t.Errorf("canceled Reconcile = %+v, want a silent stop", got)
	}
	if m.failures[2] != 1 {
		t.Errorf("failures after cancellation = %d, want 1", m.failures[2])
	}
	if _, ok := m.cooldowns[2]; ok {
		t.Errorf("cancellation set a delay: %v", m.cooldowns)
	}

	incomplete := completeMilestone()
	incomplete.OpenIssues = 2
	f.milestones = []github.MilestoneInfo{incomplete}
	if got := m.Reconcile(context.Background()); got != (IdleResult{}) {
		t.Errorf("ineligible Reconcile = %+v, want a skip", got)
	}
	if m.failures[2] != 1 {
		t.Errorf("failures after ineligibility = %d, want 1", m.failures[2])
	}

	f.milestones = []github.MilestoneInfo{completeMilestone()}
	f.onArchive = nil
	m.Reconcile(context.Background())
	if got := clock.delay(t, m, 2); got != 2*m.poll || m.failures[2] != 2 {
		t.Errorf("delay = %v, failures = %d, want twice the poll interval and 2", got, m.failures[2])
	}
}
