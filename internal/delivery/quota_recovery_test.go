package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

// Sentinels planted in the fake harness output and prompts. None of them may
// reach a pause event or a coordinator or gate log line.
const (
	secretPromptToken = "SECRET-PROMPT-TOKEN-7f3a"
	secretDiagnostic  = "DIAG-SENTINEL-91bc"
	rawLimitText      = "resets 12:20am (Europe/Warsaw)"
)

// firingClock is a runner.Clock under test control. Time only moves through
// advance, which fires every timer that has become due, so waiters wake up
// exactly when the test lets the pause expire.
type firingClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*firingTimer
}

type firingTimer struct {
	clock   *firingClock
	at      time.Time
	ch      chan time.Time
	stopped bool // guarded by clock.mu
}

func (t *firingTimer) C() <-chan time.Time { return t.ch }

func (t *firingTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	t.stopped = true
	return true
}

// timerCount reports how many timers are armed: neither fired nor stopped.
func (c *firingClock) timerCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, t := range c.timers {
		if !t.stopped {
			n++
		}
	}
	return n
}

func (c *firingClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// NewTimer implements runner.Clock. A timer that is already due fires at once.
func (c *firingClock) NewTimer(d time.Duration) runner.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &firingTimer{clock: c, at: c.now.Add(d), ch: make(chan time.Time, 1)}
	if d <= 0 {
		t.ch <- c.now
		return t
	}
	c.timers = append(c.timers, t)
	return t
}

// advance moves the clock to at and fires the timers that are due.
func (c *firingClock) advance(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = at
	live := c.timers[:0]
	for _, t := range c.timers {
		switch {
		case t.stopped:
		case !t.at.After(at):
			t.ch <- at
		default:
			live = append(live, t)
		}
	}
	c.timers = live
}

// pauseEvents collects the events delivered to the coordinator observer.
type pauseEvents struct {
	mu  sync.Mutex
	evs []runner.PauseEvent
}

func (p *pauseEvents) observe(ev runner.PauseEvent) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.evs = append(p.evs, ev)
}

func (p *pauseEvents) snapshot() []runner.PauseEvent {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]runner.PauseEvent(nil), p.evs...)
}

func (p *pauseEvents) kinds() string {
	var kinds []string
	for _, ev := range p.snapshot() {
		kinds = append(kinds, ev.Kind)
	}
	return strings.Join(kinds, ",")
}

// fakeHarness drives a fake `claude` executable through files in a state
// directory. The mode file selects the behavior of every invocation:
//
//	barrier-limit <unix>  wait until two calls run, then report a usage limit
//	hold-limit <unix>     wait for the release file, then report a usage limit
//	hold-ok               wait for the release file, then succeed
//
// Every invocation appends "<role> <fresh|resume>" to the calls file; the
// role comes from the ROLE=<name> marker in the prompt.
type fakeHarness struct {
	t      *testing.T
	dir    string
	binary string
}

func newFakeHarness(t *testing.T) *fakeHarness {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake harness requires POSIX /bin/sh")
	}
	dir := t.TempDir()
	h := &fakeHarness{t: t, dir: dir, binary: filepath.Join(dir, "claude")}
	script := fmt.Sprintf(`#!/bin/sh
S=%q
prompt=$(cat)
role=$(printf '%%s' "$prompt" | sed -n 's/.*ROLE=\([a-z]*\).*/\1/p' | head -n 1)
case "$prompt" in
*"Resuming after a provider quota pause"*) kind=resume ;;
*) kind=fresh ;;
esac
echo "$role $kind" >> "$S/calls"
echo "stderr: %s" >&2
set -- $(cat "$S/mode")
mode=$1
reset=$2
case "$mode" in
barrier-limit)
  touch "$S/started.$$"
  n=0
  while [ "$(ls "$S" | grep -c '^started\.')" -lt 2 ] && [ $n -lt 200 ]; do sleep 0.05; n=$((n+1)); done
  ;;
hold-limit|hold-ok)
  touch "$S/held.$$"
  n=0
  while [ ! -f "$S/release" ] && [ $n -lt 200 ]; do sleep 0.05; n=$((n+1)); done
  ;;
esac
case "$mode" in
barrier-limit|hold-limit)
  cat <<EOF
{"type":"system","subtype":"init","session_id":"REDACTED"}
{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"internal note %s"}]}}
{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":$reset,"rateLimitType":"five_hour"}}
%s
EOF
  exit 1
  ;;
esac
if [ "$role" = review ]; then
  cat <<'EOF'
{"type":"result","subtype":"success","is_error":false,"num_turns":1,"total_cost_usd":0,"session_id":"r1","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}
EOF
else
  cat <<'EOF'
{"type":"result","subtype":"success","is_error":false,"num_turns":1,"total_cost_usd":0,"session_id":"c1","structured_output":{"status":"success","prUrl":null,"branch":"feat/x","summary":"done"}}
EOF
fi
`, dir, secretDiagnostic, secretDiagnostic, limitEnvelope)
	if err := os.WriteFile(h.binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return h
}

// limitEnvelope is the redacted Claude terminal result of a usage limit: an
// error flagged result whose subtype is "success".
const limitEnvelope = `{"type":"result","subtype":"success","is_error":true,"duration_ms":512,"num_turns":1,"result":"You've hit your 5-hour limit · ` + rawLimitText + `","stop_reason":"stop_sequence","session_id":"00000000-0000-0000-0000-000000000000","total_cost_usd":0,"permission_denials":[],"uuid":"REDACTED"}`

// setMode selects the behavior of the following invocations.
func (h *fakeHarness) setMode(mode string) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.dir, "mode"), []byte(mode), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// release lets held invocations finish; unrelease holds later ones again.
func (h *fakeHarness) release() {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.dir, "release"), nil, 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *fakeHarness) unrelease() {
	h.t.Helper()
	if err := os.Remove(filepath.Join(h.dir, "release")); err != nil && !errors.Is(err, os.ErrNotExist) {
		h.t.Fatal(err)
	}
}

// callLines returns one "<role> <fresh|resume>" entry per invocation so far.
func (h *fakeHarness) callLines() []string {
	b, err := os.ReadFile(filepath.Join(h.dir, "calls"))
	if err != nil {
		return nil
	}
	text := strings.TrimSpace(string(b))
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// held counts invocations that reached the hold step.
func (h *fakeHarness) held() int {
	m, _ := filepath.Glob(filepath.Join(h.dir, "held.*"))
	return len(m)
}

// clearHeld forgets earlier hold markers so the next phase counts afresh.
func (h *fakeHarness) clearHeld() {
	m, _ := filepath.Glob(filepath.Join(h.dir, "held.*"))
	for _, f := range m {
		if err := os.Remove(f); err != nil {
			h.t.Fatal(err)
		}
	}
}

// whenAvailable repeats call the way the review loop does: it waits for the
// shared pause, and runs again after a skipped call or a quota failure.
func whenAvailable[T any](ctx context.Context, gate *providerGate, call func() (T, error)) (T, error) {
	for {
		if err := gate.waitAvailable(ctx, "claude"); err != nil {
			var zero T
			return zero, err
		}
		v, err := call()
		if _, quota := runner.AsQuotaError(err); quota || errors.Is(err, errProviderPaused) {
			continue
		}
		return v, err
	}
}

// TestTwoSlotQuotaRecoveryAcrossRoles runs two slots against fake claude
// executables under a controlled clock. Implementation, review, fix, conflict
// repair and archive calls share one pause: one deadline, one recovery probe
// at a time and sanitized events, all on the configured provider.
func TestTwoSlotQuotaRecoveryAcrossRoles(t *testing.T) {
	h := newFakeHarness(t)
	decoys := t.TempDir()
	for _, name := range []string{"agy", "codex"} {
		body := "#!/bin/sh\ntouch " + filepath.Join(decoys, name+".ran") + "\n"
		if err := os.WriteFile(filepath.Join(decoys, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", decoys+string(os.PathListSeparator)+os.Getenv("PATH"))

	start := time.Now().Truncate(time.Second)
	clock := &firingClock{now: start}
	first := start.Add(time.Hour)
	second := first.Add(30 * time.Minute)

	events := &pauseEvents{}
	gateLog := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(gateLog, nil))
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: logger, Observer: events.observe})
	gate := newProviderGate(pc, clock, false, "claude", logger)
	workerLog := &syncBuffer{}
	workerLogger := slog.New(slog.NewTextHandler(workerLog, nil))

	logDir := t.TempDir()
	workDir := t.TempDir()
	newCoder := func(label string) *runner.SubprocessCoder {
		return &runner.SubprocessCoder{Provider: "claude", Binary: h.binary, LogDir: logDir, RunLabel: label, SuppressStderr: true}
	}
	prompt := func(role string) string { return "ROLE=" + role + " " + secretPromptToken }

	h.setMode(fmt.Sprintf("barrier-limit %d", first.Unix()))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Slot 1 implements an issue; slot 2 reviews, then fixes, repairs a
	// conflict and archives.
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		w := &issueWorker{gate: gate, poll: 5 * time.Millisecond}
		res, err := w.implement(ctx, workerLogger, &github.Issue{Number: 1}, prompt(roleImplementation), workDir, newCoder("issue-1"), "claude")
		if err == nil && res.Status != "success" {
			err = fmt.Errorf("implementation status %q", res.Status)
		}
		errs <- err
	}()
	go func() {
		defer wg.Done()
		reviewer := gate.gateReviewer(&runner.SubprocessReviewer{Provider: "claude", Binary: h.binary, SuppressStderr: true})
		res, err := whenAvailable(ctx, gate, func() (*runner.ReviewResult, error) {
			return reviewer.Review(ctx, prompt(roleReview), workDir)
		})
		if err == nil && res.Verdict != runner.VerdictApprove {
			err = fmt.Errorf("review verdict %q", res.Verdict)
		}
		for _, role := range []string{roleFix, roleConflict, roleArchive} {
			if err != nil {
				break
			}
			coder := gate.gateCoder(newCoder("slot2-"+role), role)
			_, err = whenAvailable(ctx, gate, func() (*runner.CoderResult, error) {
				return coder.Run(ctx, prompt(role), workDir)
			})
		}
		errs <- err
	}()

	// Both slots hit the same quota window: one shared pause, one deadline.
	waitFor(t, "shared pause", func() bool { return pc.Status("claude").Paused })
	waitFor(t, "both harness calls", func() bool { return len(h.callLines()) == 2 })
	waitFor(t, "pause event", func() bool { return events.kinds() == runner.PauseEventPaused })
	// Both slots have finished their limited call and sleep in the pause.
	waitFor(t, "both slots asleep", func() bool { return clock.timerCount() == 2 })
	if st := pc.Status("claude"); !st.NextAttempt.Equal(first) || !st.ResetAt.Equal(first) || st.Probing {
		t.Fatalf("pause = %+v, want one deadline %s", st, first)
	}
	if got := events.kinds(); got != runner.PauseEventPaused {
		t.Fatalf("two slots on one window emitted %q, want a single paused event", got)
	}

	// While paused no role calls the harness, and other providers stay free.
	for _, role := range []string{roleFix, roleConflict, roleArchive} {
		_, err := gate.gateCoder(newCoder("paused-"+role), role).Run(ctx, prompt(role), workDir)
		if !errors.Is(err, errProviderPaused) {
			t.Fatalf("%s while paused: err = %v, want errProviderPaused", role, err)
		}
	}
	_, err := gate.gateReviewer(&runner.SubprocessReviewer{Provider: "claude", Binary: h.binary}).Review(ctx, prompt(roleReview), workDir)
	if !errors.Is(err, errProviderPaused) {
		t.Fatalf("review while paused: err = %v, want errProviderPaused", err)
	}
	if n := len(h.callLines()); n != 2 {
		t.Fatalf("harness called %d times while paused, want 2", n)
	}
	for _, other := range []string{"agy", "codex"} {
		if !pc.Available(other) {
			t.Errorf("provider %s paused by a claude limit", other)
		}
	}

	// At the deadline exactly one waiter probes. The probe is held in flight
	// and every other waiter stays asleep.
	h.setMode(fmt.Sprintf("hold-limit %d", second.Unix()))
	clock.advance(first)
	waitFor(t, "first probe", func() bool { return h.held() == 1 && pc.Status("claude").Probing })
	time.Sleep(100 * time.Millisecond)
	if n, held := len(h.callLines()), h.held(); n != 3 || held != 1 {
		t.Fatalf("calls=%d held=%d during probe, want exactly one probe", n, held)
	}

	// The probe fails with a later reset: the pause extends once, and the
	// waiters go back to sleep until the new deadline.
	h.release()
	waitFor(t, "extended pause", func() bool {
		st := pc.Status("claude")
		return st.Paused && !st.Probing && st.NextAttempt.Equal(second)
	})
	waitFor(t, "both slots asleep again", func() bool { return clock.timerCount() == 2 })
	if n := len(h.callLines()); n != 3 {
		t.Fatalf("calls = %d after a failed probe, want 3", n)
	}
	if got, want := events.kinds(), "paused,probe,deadline_extended"; got != want {
		t.Fatalf("events = %q, want %q", got, want)
	}

	// The next probe succeeds: recovery releases the waiters, who resume on
	// the same provider.
	h.unrelease()
	h.clearHeld()
	h.setMode("hold-ok")
	clock.advance(second)
	waitFor(t, "second probe", func() bool { return h.held() == 1 && pc.Status("claude").Probing })
	time.Sleep(100 * time.Millisecond)
	if n, held := len(h.callLines()), h.held(); n != 4 || held != 1 {
		t.Fatalf("calls=%d held=%d during second probe, want exactly one probe", n, held)
	}
	h.release()

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("slots did not finish after recovery")
	}
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("slot failed after recovery: %v", err)
		}
	}
	if st := pc.Status("claude"); st.Paused {
		t.Fatalf("provider still paused after recovery: %+v", st)
	}

	// 2 limited calls, a failed probe, a successful probe and the waiter
	// that did not win it, plus the fix, repair and archive calls. Whichever
	// waiter probed, the implementation resumed and the review repeated.
	if got, want := len(h.callLines()), 2+1+1+1+3; got != want {
		t.Errorf("harness calls = %d, want %d: %v", got, want, h.callLines())
	}
	counts := map[string]int{}
	for _, line := range h.callLines() {
		counts[line]++
	}
	if counts["implementation fresh"] != 1 || counts["implementation resume"] < 1 {
		t.Errorf("implementation must start fresh once and then resume: %v", counts)
	}
	for _, role := range []string{roleFix, roleConflict, roleArchive} {
		if counts[role+" fresh"] != 1 {
			t.Errorf("role %s ran %d times, want once: %v", role, counts[role+" fresh"], counts)
		}
	}
	if counts["review fresh"] < 1 {
		t.Errorf("review never ran: %v", counts)
	}

	wantKinds := "paused,probe,deadline_extended,probe,recovered"
	if got := events.kinds(); got != wantKinds {
		t.Fatalf("events = %q, want %q", got, wantKinds)
	}
	roles := map[string]bool{
		roleImplementation: true, roleReview: true, roleFix: true, roleConflict: true, roleArchive: true,
	}
	for _, ev := range events.snapshot() {
		if ev.Provider != "claude" || ev.Reason != runner.QuotaReasonUsageLimit || !roles[ev.Role] {
			t.Errorf("unexpected event %+v", ev)
		}
		if ev.Time.Location() != time.UTC || ev.Time.IsZero() {
			t.Errorf("event time %v is not a UTC observation time", ev.Time)
		}
	}
	evs := events.snapshot()
	if !evs[0].NextAttempt.Equal(first) || !evs[0].ResetAt.Equal(first) {
		t.Errorf("paused event = %+v, want deadline %s", evs[0], first)
	}
	if !evs[2].NextAttempt.Equal(second) || !evs[2].ResetAt.Equal(second) {
		t.Errorf("extension event = %+v, want deadline %s", evs[2], second)
	}
	for _, i := range []int{1, 3, 4} {
		if !evs[i].NextAttempt.IsZero() {
			t.Errorf("%s event carries a next attempt: %+v", evs[i].Kind, evs[i])
		}
	}

	// Recovery stays on the configured provider.
	for _, name := range []string{"agy", "codex"} {
		if _, err := os.Stat(filepath.Join(decoys, name+".ran")); err == nil {
			t.Errorf("provider %s was invoked during claude recovery", name)
		}
	}

	// Events and operator logs carry no raw diagnostics, prompts or paths.
	public := fmt.Sprintf("%+v", evs) + "\n" + logText(gateLog)
	for _, leak := range []string{secretPromptToken, secretDiagnostic, rawLimitText, "hit your", logDir, workDir, h.dir} {
		if strings.Contains(public, leak) {
			t.Errorf("events or gate log leak %q:\n%s", leak, public)
		}
	}
	worker := logText(workerLog)
	for _, leak := range []string{secretPromptToken, secretDiagnostic, rawLimitText, "hit your"} {
		if strings.Contains(worker, leak) {
			t.Errorf("worker log leaks %q:\n%s", leak, worker)
		}
	}
	if n := strings.Count(logText(gateLog), "harness quota pause"); n != len(evs) {
		t.Errorf("coordinator logged %d transitions, want %d", n, len(evs))
	}
}

// TestTwoSlotQuotaShutdownDuringPause checks that canceling the process
// while two slots wait for a shared pause ends both waits without another
// harness call or a recovery event.
func TestTwoSlotQuotaShutdownDuringPause(t *testing.T) {
	h := newFakeHarness(t)
	start := time.Now().Truncate(time.Second)
	clock := &firingClock{now: start}
	events := &pauseEvents{}
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger(), Observer: events.observe})
	gate := newProviderGate(pc, clock, false, "claude", discardLogger())
	h.setMode(fmt.Sprintf("barrier-limit %d", start.Add(time.Hour).Unix()))
	workerLog := &syncBuffer{}
	workerLogger := slog.New(slog.NewTextHandler(workerLog, nil))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	errs := make(chan error, 2)
	for i := 1; i <= 2; i++ {
		go func(n int) {
			w := &issueWorker{gate: gate, poll: 5 * time.Millisecond}
			coder := &runner.SubprocessCoder{Provider: "claude", Binary: h.binary, SuppressStderr: true}
			_, err := w.implement(ctx, workerLogger, &github.Issue{Number: n}, "ROLE=implementation", dir, coder, "claude")
			errs <- err
		}(i)
	}
	waitFor(t, "shared pause", func() bool { return pc.Status("claude").Paused })
	waitFor(t, "both calls", func() bool { return len(h.callLines()) == 2 })
	// Cancel only once both workers are asleep in the pause, so the shutdown
	// interrupts the wait and not the harness call itself.
	waitFor(t, "both slots paused", func() bool {
		return strings.Count(logText(workerLog), "implementation paused by provider quota") == 2
	})

	cancel()
	for i := 0; i < 2; i++ {
		select {
		case err := <-errs:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("err = %v, want context.Canceled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a slot stayed blocked after shutdown")
		}
	}
	if n := len(h.callLines()); n != 2 {
		t.Errorf("harness calls = %d after shutdown, want 2", n)
	}
	if got := events.kinds(); got != runner.PauseEventPaused {
		t.Errorf("events = %q, want only the pause", got)
	}
}
