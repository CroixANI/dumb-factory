package limits

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/dashboard"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

var t0 = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

const patience = 10 * time.Second

type testClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*testTimer
	waits  chan time.Duration
}

type testTimer struct {
	clock *testClock
	at    time.Time
	fired chan time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) NewTimer(d time.Duration) runner.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &testTimer{clock: c, at: c.now.Add(d), fired: make(chan time.Time, 1)}
	c.timers = append(c.timers, timer)
	c.waits <- d
	return timer
}

func (t *testTimer) C() <-chan time.Time { return t.fired }

func (t *testTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	for i, other := range t.clock.timers {
		if other == t {
			t.clock.timers = append(t.clock.timers[:i], t.clock.timers[i+1:]...)
			return true
		}
	}
	return false
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for _, timer := range c.timers {
		if !timer.at.After(c.now) {
			select {
			case timer.fired <- c.now:
			default:
			}
		}
	}
}

type noTicker struct{}

func (noTicker) C() <-chan time.Time { return nil }
func (noTicker) Stop()               {}

type reply struct {
	entries []store.ProviderLimits
	reason  Reason
}

type fakeProvider struct {
	started chan struct{}
	ended   chan struct{}
	replies chan reply
}

func newFakeProvider() *fakeProvider {
	return &fakeProvider{started: make(chan struct{}, 16), ended: make(chan struct{}, 16), replies: make(chan reply)}
}

func (p *fakeProvider) read(ctx context.Context, _ Program) ([]store.ProviderLimits, Reason) {
	p.started <- struct{}{}
	defer func() { p.ended <- struct{}{} }()
	select {
	case r := <-p.replies:
		return r.entries, r.reason
	case <-ctx.Done():
		return nil, ReasonError
	}
}

type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type harness struct {
	t         *testing.T
	st        *store.Store
	writer    *store.Writer
	clock     *testClock
	logs      *logBuffer
	page      string
	snapshots chan *store.Snapshot
	stop      func()
}

func newHarness(t *testing.T, stored ...store.ProviderLimits) *harness {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) > 0 {
		if err := os.MkdirAll(st.Dir(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := st.WriteLimits(stored); err != nil {
			t.Fatal(err)
		}
	}
	h := &harness{
		t: t, st: st, logs: &logBuffer{}, page: filepath.Join(dir, dashboard.FileName),
		clock:     &testClock{now: t0, waits: make(chan time.Duration, 256)},
		snapshots: make(chan *store.Snapshot, 256),
	}
	static := dashboard.NewStatic(h.page, dashboard.StaticOptions{Repository: "o/r", Slots: 1, Warn: func(err error) { t.Error(err) }})
	h.writer, err = store.NewWriter(st, store.Recovery{}, store.WriterOptions{
		Repository: "o/r", Slots: 1, Now: h.clock.Now, Providers: []string{config.ProviderClaude, config.ProviderCodex},
		NewTicker: func(time.Duration) store.Ticker { return noTicker{} },
		Warn:      func(err error) { t.Error(err) },
		OnSnapshot: func(s *store.Snapshot) {
			static.Publish(s)
			h.snapshots <- s
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if h.stop != nil {
			h.stop()
		}
		ctx, cancel := context.WithTimeout(context.Background(), patience)
		defer cancel()
		if err := h.writer.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	h.snapshot("startup", func(*store.Snapshot) bool { return true })
	return h
}

func (h *harness) start(interval time.Duration, programs map[string]Program, adapters map[string]Adapter) {
	h.t.Helper()
	h.stop = start(context.Background(), Options{
		Programs: programs, Interval: interval, Writer: h.writer,
		Logger: slog.New(slog.NewTextHandler(h.logs, nil)), Clock: h.clock,
	}, adapters)
}

func (h *harness) startFakes(interval time.Duration, providers map[string]*fakeProvider) {
	h.t.Helper()
	programs, adapters := map[string]Program{}, map[string]Adapter{}
	for name, p := range providers {
		programs[name], adapters[name] = Program{}, p.read
	}
	h.start(interval, programs, adapters)
}

func (h *harness) requireWait(stage string, want time.Duration) {
	h.t.Helper()
	select {
	case got := <-h.clock.waits:
		if got != want {
			h.t.Fatalf("%s: the collector waits %s, want %s", stage, got, want)
		}
	case <-time.After(patience):
		h.t.Fatalf("%s: the collector does not wait", stage)
	}
}

func (h *harness) snapshot(stage string, match func(*store.Snapshot) bool) *store.Snapshot {
	h.t.Helper()
	deadline := time.After(patience)
	for {
		select {
		case s := <-h.snapshots:
			if match(s) {
				return s
			}
		case <-deadline:
			h.t.Fatalf("%s: no matching snapshot", stage)
		}
	}
}

func (h *harness) refreshed(stage string) *store.Snapshot {
	h.t.Helper()
	now := h.clock.Now()
	return h.snapshot(stage, func(s *store.Snapshot) bool { return s.GeneratedAt.Equal(now) })
}

func (h *harness) receive(stage string, events <-chan struct{}) {
	h.t.Helper()
	select {
	case <-events:
	case <-time.After(patience):
		h.t.Fatalf("%s: nothing happened", stage)
	}
}

func (h *harness) requireIdle(stage string, p *fakeProvider) {
	h.t.Helper()
	if len(p.started) > 0 {
		h.t.Fatalf("%s: unexpected read", stage)
	}
}

func weeklyReading(used float64) []store.ProviderLimits {
	return []store.ProviderLimits{codexEntry("", "", usedWindow(store.LimitWindowWeekly, used, t0.Add(100*time.Hour).Unix()))}
}

func stored(provider string, used float64, at time.Time) store.ProviderLimits {
	l := weeklyReading(used)[0]
	l.Provider, l.ObservedAt = provider, at
	return l
}

func hasReading(provider string, used float64, at time.Time) func(*store.Snapshot) bool {
	return func(s *store.Snapshot) bool {
		for _, l := range s.ProviderLimits {
			if l.Provider == provider && l.ObservedAt.Equal(at) && len(l.Windows) == 1 && *l.Windows[0].UsedPercent == used {
				return true
			}
		}
		return false
	}
}

func TestCollectorReadsAtTheInterval(t *testing.T) {
	h, codex := newHarness(t), newFakeProvider()
	h.startFakes(10*time.Minute, map[string]*fakeProvider{config.ProviderCodex: codex})
	for i, used := range []float64{0, 5} {
		h.receive("read", codex.started)
		h.requireWait("reading", readTimeout)
		h.clock.advance(3 * time.Second)
		codex.replies <- reply{entries: weeklyReading(used)}
		h.requireWait("answered", 10*time.Minute-3*time.Second)
		h.snapshot("answered", hasReading(config.ProviderCodex, used, t0.Add(time.Duration(i)*10*time.Minute)))
		h.requireIdle("answered", codex)
		h.clock.advance(10*time.Minute - 3*time.Second)
	}
	h.receive("third read", codex.started)
	if logs := h.logs.String(); logs != "" {
		t.Errorf("successful reads are logged:\n%s", logs)
	}
}

func TestCollectorSkipsARecentReading(t *testing.T) {
	for name, tc := range map[string]struct {
		stored []store.ProviderLimits
		run    bool
	}{
		"from a run":      {run: true},
		"after a restart": {stored: []store.ProviderLimits{stored(config.ProviderCodex, 7, t0.Add(-3*time.Minute))}},
	} {
		t.Run(name, func(t *testing.T) {
			h, codex := newHarness(t, tc.stored...), newFakeProvider()
			if tc.run {
				h.writer.RecordLimits(config.ProviderCodex, t0.Add(-3*time.Minute), weeklyReading(7))
				h.snapshot("run", hasReading(config.ProviderCodex, 7, t0.Add(-3*time.Minute)))
			}
			h.startFakes(10*time.Minute, map[string]*fakeProvider{config.ProviderCodex: codex})
			h.requireWait("recent reading", 7*time.Minute)
			h.clock.advance(5 * time.Minute)
			h.writer.RecordLimits(config.ProviderCodex, t0.Add(4*time.Minute), weeklyReading(8))
			h.snapshot("newer reading", hasReading(config.ProviderCodex, 8, t0.Add(4*time.Minute)))
			h.clock.advance(2 * time.Minute)
			h.requireWait("newer reading", 7*time.Minute)
			h.requireIdle("newer reading", codex)
			h.clock.advance(7 * time.Minute)
			h.receive("old reading", codex.started)
		})
	}
}

func TestLongestDelayKeepsClocksApart(t *testing.T) {
	const interval = 10 * time.Minute
	for name, tc := range map[string]struct {
		untilPlanned time.Duration
		ages         []time.Duration
		want         time.Duration
	}{
		"no reading":                         {untilPlanned: 4 * time.Minute, want: 4 * time.Minute},
		"fresh reading after a planned read": {untilPlanned: -time.Hour, ages: []time.Duration{3 * time.Minute}, want: 7 * time.Minute},
		"fresh reading during a backoff":     {untilPlanned: time.Hour, ages: []time.Duration{3 * time.Minute}, want: time.Hour},
		"newest of several readings":         {ages: []time.Duration{8 * time.Minute, time.Minute, 5 * time.Hour}, want: 9 * time.Minute},
		"reading of this moment":             {ages: []time.Duration{0}, want: interval},
		"reading as old as the interval":     {ages: []time.Duration{interval}},
		"reading from the future":            {ages: []time.Duration{-time.Second}},
	} {
		if got := longestDelay(tc.untilPlanned, interval, tc.ages); got != tc.want {
			t.Errorf("%s: delay = %s, want %s", name, got, tc.want)
		}
	}
}

func TestCollectorReplacesAReadingFromTheFuture(t *testing.T) {
	h, codex := newHarness(t, stored(config.ProviderCodex, 7, t0.Add(5*time.Hour))), newFakeProvider()
	h.startFakes(10*time.Minute, map[string]*fakeProvider{config.ProviderCodex: codex})
	h.receive("read", codex.started)
	h.requireWait("reading", readTimeout)
	codex.replies <- reply{entries: weeklyReading(9)}
	h.requireWait("answered", 10*time.Minute)
	h.snapshot("answered", hasReading(config.ProviderCodex, 9, t0))
}

func TestCollectorBacksOffPerProvider(t *testing.T) {
	old := t0.Add(-29 * time.Minute)
	h, codex := newHarness(t, stored(config.ProviderCodex, 7, old)), newFakeProvider()
	h.startFakes(15*time.Minute, map[string]*fakeProvider{config.ProviderCodex: codex})
	kept := hasReading(config.ProviderCodex, 7, old)
	fail := func(reason Reason, next time.Duration) {
		t.Helper()
		h.receive("read", codex.started)
		h.requireWait("reading", readTimeout)
		codex.replies <- reply{reason: reason}
		for ; next > 0; next -= 15 * time.Minute {
			h.requireWait("failed", 15*time.Minute)
			h.requireIdle("failed", codex)
			if !kept(h.refreshed("failed")) {
				t.Fatal("a failed read changed the reading")
			}
			h.clock.advance(15 * time.Minute)
		}
	}
	fail(ReasonNotSignedIn, 30*time.Minute)
	page, err := os.ReadFile(h.page)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page), `<span class="limit-old">stale</span>`) {
		t.Error("the page does not age a reading while reads fail")
	}
	fail(ReasonError, time.Hour)
	fail(ReasonError, 2*time.Hour)
	fail(ReasonMalformed, 2*time.Hour)
	h.receive("read", codex.started)
	h.requireWait("reading", readTimeout)
	codex.replies <- reply{entries: weeklyReading(8)}
	h.requireWait("recovered", 15*time.Minute)
	kept = hasReading(config.ProviderCodex, 8, h.clock.Now())
	h.snapshot("recovered", kept)
	h.clock.advance(15 * time.Minute)
	fail(ReasonError, 30*time.Minute)

	lines := strings.Split(strings.TrimSpace(h.logs.String()), "\n")
	want := []string{
		"provider=codex reason=not_signed_in next_read_in=30m0s",
		"provider=codex reason=malformed failed_reads=4",
		"provider=codex reason=error next_read_in=30m0s",
	}
	if len(lines) != len(want) {
		t.Fatalf("logs = %q, want the first failure, the recovery and the next failure", lines)
	}
	for i := range want {
		if !strings.HasSuffix(lines[i], want[i]) {
			t.Errorf("log = %q, want %q", lines[i], want[i])
		}
	}
}

func TestCollectorStopsAProviderThatUsedTheModel(t *testing.T) {
	const interval = 10 * time.Minute
	h, codex, claude := newHarness(t), newFakeProvider(), newFakeProvider()
	providers := map[string]*fakeProvider{config.ProviderCodex: codex, config.ProviderClaude: claude}
	h.startFakes(interval, providers)
	codexRead := func() {
		t.Helper()
		h.receive("read", codex.started)
		h.requireWait("reading", readTimeout)
		codex.replies <- reply{entries: weeklyReading(1)}
		h.receive("read ended", codex.ended)
		h.requireWait("answered", interval)
		h.snapshot("answered", hasReading(config.ProviderCodex, 1, h.clock.Now()))
	}
	bothRead := func(reason Reason) {
		t.Helper()
		h.receive("read", claude.started)
		h.receive("read", codex.started)
		h.requireWait("reading", readTimeout)
		claude.replies <- reply{reason: reason}
		h.receive("claude ended", claude.ended)
		h.requireWait("claude answered", readTimeout)
		codex.replies <- reply{entries: weeklyReading(1)}
		h.receive("codex ended", codex.ended)
		h.requireWait("codex answered", interval)
		h.snapshot("codex answered", hasReading(config.ProviderCodex, 1, h.clock.Now()))
	}
	bothRead(ReasonError)
	h.clock.advance(interval)
	codexRead()
	h.clock.advance(interval)
	bothRead(ReasonModelUsed)

	run := h.clock.Now().Add(time.Hour)
	for hour := 1; hour <= 24; hour++ {
		h.clock.advance(time.Hour)
		codexRead()
		h.requireIdle("hours after the model use", claude)
		if hour == 1 {
			h.writer.RecordLimits(config.ProviderClaude, run, weeklyReading(7))
			h.snapshot("run reading", hasReading(config.ProviderClaude, 7, run))
		}
	}

	lines := strings.Split(strings.TrimSpace(h.logs.String()), "\n")
	want := []string{
		"provider=claude reason=error next_read_in=20m0s",
		`not reading this provider again before a restart" provider=claude reason=model_used`,
	}
	if len(lines) != len(want) {
		t.Fatalf("logs = %q, want the first failure and one stop warning", lines)
	}
	for i := range want {
		if !strings.HasSuffix(lines[i], want[i]) || !strings.Contains(lines[i], "level=WARN") {
			t.Errorf("log = %q, want a warning ending in %q", lines[i], want[i])
		}
	}

	h.stop()
	h.startFakes(interval, providers)
	h.receive("read after a restart", claude.started)
}

func TestHangingProviderDelaysNoOther(t *testing.T) {
	h, codex, claude := newHarness(t), newFakeProvider(), newFakeProvider()
	h.startFakes(10*time.Minute, map[string]*fakeProvider{config.ProviderCodex: codex, config.ProviderClaude: claude})
	h.receive("hanging read", codex.started)
	h.receive("other read", claude.started)
	h.requireWait("reading", readTimeout)
	h.clock.advance(time.Second)
	claude.replies <- reply{entries: weeklyReading(3)}
	h.requireWait("other answered", readTimeout-time.Second)
	h.snapshot("other answered", hasReading(config.ProviderClaude, 3, t0))
	h.clock.advance(readTimeout - time.Second)
	h.receive("time limit", codex.ended)
	h.requireWait("canceled", 10*time.Minute-readTimeout)
	h.requireWait("timed out", 10*time.Minute-readTimeout)
	if logs := h.logs.String(); !strings.Contains(logs, "provider=codex reason=timeout") {
		t.Errorf("logs = %q, want a timeout", logs)
	}
	h.clock.advance(10*time.Minute - readTimeout)
	h.receive("next read of the other provider", claude.started)
	h.requireIdle("backoff", codex)
}

func TestCollectorStopsDuringARead(t *testing.T) {
	h, codex, claude := newHarness(t), newFakeProvider(), newFakeProvider()
	h.startFakes(10*time.Minute, map[string]*fakeProvider{config.ProviderCodex: codex, config.ProviderClaude: claude})
	h.receive("read", codex.started)
	h.receive("read", claude.started)
	h.stop()
	if len(codex.ended) != 1 || len(claude.ended) != 1 {
		t.Error("the collector stopped before its reads")
	}
	if logs := h.logs.String(); logs != "" {
		t.Errorf("shutdown is logged as a failure:\n%s", logs)
	}
}

func TestCollectorWithoutAdaptersOnlyAgesThePage(t *testing.T) {
	for name, programs := range map[string]map[string]Program{
		"no providers":         {},
		"no adapter available": {config.ProviderClaude: {}, config.ProviderAntigravity: {}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, stored(config.ProviderClaude, 7, t0))
			updated := h.writer.Snapshot().UpdatedAt
			h.start(10*time.Minute, programs, map[string]Adapter{config.ProviderCodex: newFakeProvider().read})
			for i := 0; i < 4; i++ {
				h.requireWait("idle", 10*time.Minute)
				h.clock.advance(10 * time.Minute)
				if s := h.refreshed("idle"); !s.UpdatedAt.Equal(updated) || !hasReading(config.ProviderClaude, 7, t0)(s) {
					t.Errorf("an idle pass changed the data: %+v", s)
				}
			}
			page, err := os.ReadFile(h.page)
			if err != nil || !strings.Contains(string(page), `<span class="limit-old">stale</span>`) {
				t.Errorf("the page does not age an idle reading: %v", err)
			}
			if logs := h.logs.String(); logs != "" {
				t.Errorf("unexpected logs:\n%s", logs)
			}
		})
	}
}

func TestCodexProcessEndsWithTheRead(t *testing.T) {
	for name, end := range map[string]func(*harness){
		"shutdown":   func(h *harness) { h.stop() },
		"time limit": func(h *harness) { h.clock.advance(readTimeout) },
	} {
		t.Run(name, func(t *testing.T) {
			requireEmpty := isolateTemporaryFiles(t)
			h, program := newHarness(t), installCodex(t, "hang")
			ended := make(chan struct{}, 1)
			h.start(10*time.Minute, map[string]Program{config.ProviderCodex: program}, map[string]Adapter{
				config.ProviderCodex: func(ctx context.Context, p Program) ([]store.ProviderLimits, Reason) {
					defer func() { ended <- struct{}{} }()
					return readCodex(ctx, p)
				},
			})
			h.requireWait("reading", readTimeout)
			deadline := time.Now().Add(patience)
			for !testcmd.Exists(filepath.Join(filepath.Dir(program.Binary), "answered")) {
				if time.Now().After(deadline) {
					t.Fatal("codex received no request")
				}
				time.Sleep(time.Millisecond)
			}
			if got := recordedCall(t, program).Requests; got != fixture(t, "codex-requests.jsonl") {
				t.Fatalf("codex received %q", got)
			}
			begin := time.Now()
			end(h)
			h.receive(name, ended)
			if elapsed := time.Since(begin); elapsed > patience {
				t.Errorf("the read ended after %s", elapsed)
			}
			requireEmpty()
		})
	}
}

func TestCodexLimitsStayPrivateOnTheWayToThePage(t *testing.T) {
	for name, tc := range map[string]struct{ answer, want string }{
		"both windows":  {fixture(t, "codex-both.json"), `<span>5h 0%</span> · <span class="limit-strong">wk 34%</span></span>`},
		"only weekly":   {fixture(t, "codex-weekly.json"), `<span class="mono limit-used"><span class="limit-strong">wk 12%</span></span>`},
		"failed answer": {`{"id":2,"error":{"code":-32603,"message":"MARKER-FAILURE"}}`, `<span>5h 0%</span> · <span>wk 0%</span> <span class="no-data-yet">no data yet</span>`},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.start(10*time.Minute, map[string]Program{config.ProviderCodex: installCodex(t, tc.answer)}, adapters)
			h.requireWait("reading", readTimeout)
			h.requireWait("answered", 10*time.Minute)
			h.stop()
			ctx, cancel := context.WithTimeout(context.Background(), patience)
			defer cancel()
			if err := h.writer.Close(ctx); err != nil {
				t.Fatal(err)
			}
			page, err := os.ReadFile(h.page)
			if err != nil {
				t.Fatal(err)
			}
			_, row, _ := strings.Cut(string(page), ` data-provider="codex"`)
			row, _, _ = strings.Cut(row, "</li>")
			if !strings.Contains(row, tc.want) {
				t.Errorf("row lacks %q:\n%s", tc.want, row)
			}
			snapshot, err := json.Marshal(h.writer.Snapshot())
			if err != nil {
				t.Fatal(err)
			}
			limits, err := os.ReadFile(h.st.LimitsPath())
			if failed := name == "failed answer"; failed != os.IsNotExist(err) {
				t.Errorf("limits file: %v", err)
			}
			for where, text := range map[string]string{"page": string(page), "snapshot": string(snapshot), "limits.json": string(limits), "log": h.logs.String()} {
				if strings.Contains(text, markerPrefix) {
					t.Errorf("%s contains private provider data:\n%s", where, text)
				}
			}
		})
	}
}
