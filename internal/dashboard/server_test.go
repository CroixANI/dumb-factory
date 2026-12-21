package dashboard

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/store"
	"dumb-factory/internal/testnet"
)

// testClient opens one connection per request, so no pre-dialed idle
// connection delays a graceful shutdown.
var testClient = &http.Client{
	Transport: &http.Transport{DisableKeepAlives: true},
	Timeout:   5 * time.Second,
}

func startServer(t *testing.T, opts ServerOptions) (*Server, string) {
	t.Helper()
	testnet.RequireLoopback(t)
	if opts.Warn == nil {
		opts.Warn = func(err error) { t.Errorf("warn: %v", err) }
	}
	s := NewServer(opts)
	if err := s.Start("127.0.0.1:0"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	})
	return s, "http://" + s.Addr().String()
}

func get(t *testing.T, url string) (*http.Response, string) {
	t.Helper()
	resp, err := testClient.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", url, err)
	}
	return resp, string(body)
}

func getStatus(t *testing.T, base string) Status {
	t.Helper()
	resp, body := get(t, base+StatusPath)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status code = %d", resp.StatusCode)
	}
	var st Status
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatalf("decode status: %v\n%s", err, body)
	}
	return st
}

func activeSnap(issue int, at time.Time) *store.Snapshot {
	run := store.RunSummary{
		RunID: fmt.Sprintf("run-%d", issue), Kind: store.KindIssue, IssueNumber: issue, Slot: 1,
		Status: store.StatusRunning, Stage: store.StageCoding, StartedAt: at, UpdatedAt: at,
		Steps: []store.Step{{Role: "coder", Provider: "claude"}},
	}
	snap := &store.Snapshot{GeneratedAt: at, Active: []store.RunSummary{run}}
	snap.Aggregates = store.Aggregate(snap.Active)
	return snap
}

func TestServerBindsNothingUntilStarted(t *testing.T) {
	s := NewServer(ServerOptions{})
	if s.Addr() != nil {
		t.Fatalf("Addr = %v before Start", s.Addr())
	}
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown without Start: %v", err)
	}
	if err := NewServer(ServerOptions{}).Start(""); err == nil {
		t.Fatal("Start with an empty address must fail instead of picking one")
	}
}

func TestServerServesPageAndStatus(t *testing.T) {
	s, base := startServer(t, ServerOptions{Repository: "owner/repo", Slots: 2})
	s.Publish(activeSnap(42, t0))

	resp, page := get(t, base+"/")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("GET / = %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if resp.Header.Get("Cache-Control") != "no-store" || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "img-src data:;") {
		t.Errorf("missing no-store or CSP headers: %v", resp.Header)
	}
	for _, want := range []string{`data-live="1"`, "owner/repo", "#42", "Live view of snapshot", "setInterval", `fetch("api/status"`} {
		if !strings.Contains(page, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(page, "http://") || strings.Contains(page, "https://") {
		t.Errorf("page references an external resource")
	}
	if n := strings.Count(page, "<script"); n != 1 {
		t.Errorf("script elements = %d, want 1", n)
	}

	st := getStatus(t, base)
	if st.Repository != "owner/repo" || st.Slots != 2 || len(st.Active) != 1 || st.Active[0].IssueNumber != 42 {
		t.Fatalf("unexpected status: %+v", st)
	}
	if st.GeneratedAt == nil || !st.GeneratedAt.Equal(t0) || st.Recent == nil || st.Providers == nil {
		t.Fatalf("status fields not populated: %+v", st)
	}
	// Unknown cost is null, not a measured zero.
	if st.Aggregates.Usage.CostUSD.Total != nil || st.Aggregates.Usage.CostUSD.Eligible != 1 {
		t.Errorf("unknown cost reported as %+v", st.Aggregates.Usage.CostUSD)
	}

	resp, body := get(t, base+"/missing")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET /missing = %d %q", resp.StatusCode, body)
	}
	for _, path := range []string{"/", StatusPath} {
		post, err := testClient.Post(base+path, "text/plain", strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		_ = post.Body.Close()
		if post.StatusCode != http.StatusMethodNotAllowed || post.Header.Get("Allow") != "GET, HEAD" {
			t.Errorf("POST %s = %d allow %q", path, post.StatusCode, post.Header.Get("Allow"))
		}
	}
	head, err := testClient.Head(base + StatusPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = head.Body.Close()
	if head.StatusCode != http.StatusOK || head.ContentLength <= 0 {
		t.Errorf("HEAD = %d length %d", head.StatusCode, head.ContentLength)
	}
}

func TestServerRefreshesAfterPublish(t *testing.T) {
	s, base := startServer(t, ServerOptions{RefreshInterval: 1500 * time.Millisecond})
	empty := getStatus(t, base)
	if len(empty.Active) != 0 || empty.GeneratedAt != nil {
		t.Fatalf("initial status not empty: %+v", empty)
	}
	_, page := get(t, base+"/")
	if !strings.Contains(page, `data-refresh="1500"`) || !strings.Contains(page, "No active runs.") {
		t.Fatalf("initial page wrong:\n%s", page)
	}

	s.Publish(activeSnap(7, t0))
	st := getStatus(t, base)
	if st.Version <= empty.Version || len(st.Active) != 1 || st.Active[0].IssueNumber != 7 {
		t.Fatalf("status did not refresh: %+v", st)
	}
	resp, page := get(t, base+"/")
	if !strings.Contains(page, "#7") || !strings.Contains(page, fmt.Sprintf(`data-version="%d"`, st.Version)) {
		t.Fatalf("page did not refresh:\n%s", page)
	}
	if resp.Header.Get("X-Dashboard-Version") != fmt.Sprint(st.Version) {
		t.Errorf("version header = %q, want %d", resp.Header.Get("X-Dashboard-Version"), st.Version)
	}
	if s.Version() != st.Version {
		t.Errorf("Version() = %d, want %d", s.Version(), st.Version)
	}
}

func TestServerBoundsHistory(t *testing.T) {
	snap := &store.Snapshot{GeneratedAt: t0}
	for i := 0; i < 5; i++ {
		snap.Recent = append(snap.Recent, finishedRun(i))
	}
	s, base := startServer(t, ServerOptions{HistoryLimit: 2})
	s.Publish(snap)
	st := getStatus(t, base)
	if len(st.Recent) != 2 || st.Recent[0].RunID != "run-000" {
		t.Fatalf("recent = %+v", st.Recent)
	}
}

func TestServerCountdownFollowsDeadlineChanges(t *testing.T) {
	s, base := startServer(t, ServerOptions{})
	first := time.Now().Add(10 * time.Minute).UTC().Truncate(time.Second)
	s.SetProviders([]ProviderPause{{Provider: "claude", Paused: true, Reason: "usage_limit", ObservedAt: t0, NextAttempt: first, Slots: []int{2, 1}}})
	_, page := get(t, base+"/")
	if !strings.Contains(page, `data-deadline="`+first.Format(time.RFC3339)+`"`) {
		t.Fatalf("page has no countdown to %s:\n%s", first, page)
	}
	v1 := getStatus(t, base)

	extended := first.Add(30 * time.Minute)
	s.SetProviders([]ProviderPause{{Provider: "claude", Paused: true, Reason: "usage_limit", ObservedAt: t0.Add(time.Minute), NextAttempt: extended, Slots: []int{1, 2, 3}}})
	_, page = get(t, base+"/")
	if strings.Contains(page, first.Format(time.RFC3339)) || !strings.Contains(page, `data-deadline="`+extended.Format(time.RFC3339)+`"`) {
		t.Fatalf("countdown did not follow the extended deadline:\n%s", page)
	}
	if n := strings.Count(page, `class="notice"`); n != 1 {
		t.Errorf("notices = %d, want one shared notice", n)
	}
	st := getStatus(t, base)
	if st.Version <= v1.Version || len(st.Providers) != 1 {
		t.Fatalf("status = %+v", st)
	}
	p := st.Providers[0]
	if p.Status != "paused" || p.NextAttempt == nil || !p.NextAttempt.Equal(extended) || fmt.Sprint(p.Slots) != "[1 2 3]" {
		t.Fatalf("provider = %+v", p)
	}
}

func TestServerExpiredDeadlineIsNotRecovery(t *testing.T) {
	s, base := startServer(t, ServerOptions{})
	past := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	s.SetProviders([]ProviderPause{{Provider: "codex", Paused: true, Probing: true, ObservedAt: past, NextAttempt: past, Slots: []int{1}}})

	st := getStatus(t, base)
	if len(st.Providers) != 1 || st.Providers[0].Status != "probing" || st.Providers[0].NextAttempt == nil {
		t.Fatalf("expired deadline changed provider state: %+v", st.Providers)
	}
	_, page := get(t, base+"/")
	if !strings.Contains(page, `class="notice"`) || strings.Contains(page, "codex</strong> recovered") {
		t.Fatalf("expired countdown implied recovery:\n%s", page)
	}
	if !strings.Contains(page, "waiting for the factory to report recovery") {
		t.Errorf("page does not explain an expired countdown")
	}

	s.SetProviders([]ProviderPause{{Provider: "codex", ObservedAt: time.Now(), Slots: []int{1}}})
	st = getStatus(t, base)
	if st.Providers[0].Status != "recovered" || st.Providers[0].NextAttempt != nil {
		t.Fatalf("reported recovery not served: %+v", st.Providers[0])
	}
	_, page = get(t, base+"/")
	if strings.Contains(page, `class="notice"`) || strings.Contains(page, `data-deadline="`) || !strings.Contains(page, "codex</strong> recovered") {
		t.Fatalf("recovered provider still shown as paused:\n%s", page)
	}
}

func TestServerCopiesProviders(t *testing.T) {
	s := NewServer(ServerOptions{})
	in := []ProviderPause{{Provider: "claude", Paused: true, Slots: []int{1}}}
	s.SetProviders(in)
	in[0].Provider, in[0].Slots[0] = "mutated", 9
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, StatusPath, nil))
	var st Status
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Providers[0].Provider != "claude" || st.Providers[0].Slots[0] != 1 {
		t.Fatalf("server shares caller's slice: %+v", st.Providers[0])
	}
}

func TestServerExcludesTranscripts(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "issue-7-coder.log")
	const secret = "TRANSCRIPT-CONTENT-a91c"
	if err := os.WriteFile(logPath, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap := activeSnap(7, t0)
	snap.Active[0].Steps = []store.Step{{Role: "coder", Provider: "claude", LogFile: logPath}}
	s, base := startServer(t, ServerOptions{})
	s.Publish(snap)
	_, page := get(t, base+"/")
	_, status := get(t, base+StatusPath)
	for name, body := range map[string]string{"page": page, "status": status} {
		if strings.Contains(body, secret) {
			t.Errorf("transcript content leaked into the %s", name)
		}
		if !strings.Contains(body, "issue-7-coder.log") {
			t.Errorf("%s does not reference the log path", name)
		}
	}
}

func TestServerConcurrentReaders(t *testing.T) {
	s, base := startServer(t, ServerOptions{})
	stop := make(chan struct{})
	var writers sync.WaitGroup
	writers.Add(1)
	go func() {
		defer writers.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			s.Publish(activeSnap(i, t0.Add(time.Duration(i)*time.Second)))
			s.SetProviders([]ProviderPause{{Provider: "claude", Paused: i%2 == 0, NextAttempt: t0.Add(time.Duration(i) * time.Minute), Slots: []int{1}}})
		}
	}()

	client := testClient
	var readers sync.WaitGroup
	errs := make(chan error, 64)
	for r := 0; r < 8; r++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			var last uint64
			for i := 0; i < 25; i++ {
				resp, err := client.Get(base + StatusPath)
				if err != nil {
					errs <- err
					return
				}
				var st Status
				err = json.NewDecoder(resp.Body).Decode(&st)
				_ = resp.Body.Close()
				if err != nil {
					errs <- fmt.Errorf("decode: %w", err)
					return
				}
				if st.Version < last {
					errs <- fmt.Errorf("version went back from %d to %d", last, st.Version)
					return
				}
				last = st.Version
				resp, err = client.Get(base + "/")
				if err != nil {
					errs <- err
					return
				}
				body, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if err != nil {
					errs <- err
					return
				}
				if !strings.HasSuffix(strings.TrimSpace(string(body)), "</html>") {
					errs <- errors.New("partial page served")
					return
				}
			}
		}()
	}
	readers.Wait()
	close(stop)
	writers.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestServerBindFailure(t *testing.T) {
	testnet.RequireLoopback(t)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	s := NewServer(ServerOptions{})
	err = s.Start(busy.Addr().String())
	if err == nil || !strings.Contains(err.Error(), busy.Addr().String()) {
		t.Fatalf("Start on a busy address = %v", err)
	}
	if s.Addr() != nil {
		t.Fatalf("Addr = %v after bind failure", s.Addr())
	}
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown after bind failure: %v", err)
	}
}

func TestServerGracefulShutdown(t *testing.T) {
	testnet.RequireLoopback(t)
	s := NewServer(ServerOptions{Warn: func(err error) { t.Errorf("warn: %v", err) }})
	entered, release := make(chan struct{}), make(chan struct{})
	s.wrap = func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-release
			h.ServeHTTP(w, r)
		})
	}
	if err := s.Start("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	addr := s.Addr().String()
	if err := s.Start("127.0.0.1:0"); err == nil {
		t.Fatal("second Start succeeded")
	}

	// An in-flight request is completed before Shutdown returns.
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "GET /api/status HTTP/1.1\r\nHost: test\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	<-entered
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		done <- s.Shutdown(ctx)
	}()
	select {
	case err := <-done:
		t.Fatalf("Shutdown returned before the in-flight request finished: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("in-flight request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("in-flight status = %d", resp.StatusCode)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown did not return")
	}

	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		_ = c.Close()
		t.Fatal("server still accepts connections after Shutdown")
	}
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatalf("second Shutdown: %v", err)
	}
	if err := s.Start("127.0.0.1:0"); err == nil {
		t.Fatal("Start after Shutdown succeeded")
	}
}

func TestServerShutdownDeadline(t *testing.T) {
	testnet.RequireLoopback(t)
	s := NewServer(ServerOptions{})
	if err := s.Start("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", s.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\n"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := s.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown past deadline = %v, want deadline exceeded", err)
	}
	if c, err := net.DialTimeout("tcp", s.Addr().String(), time.Second); err == nil {
		_ = c.Close()
		t.Fatal("server still listening after forced shutdown")
	}
}

// TestServerWithWriter serves snapshots published by the telemetry writer.
func TestServerWithWriter(t *testing.T) {
	st, err := store.Open(t.TempDir(), "owner", "repo")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := st.Recover(t0)
	if err != nil {
		t.Fatal(err)
	}
	srv, base := startServer(t, ServerOptions{Repository: "owner/repo", Slots: 1})
	w, err := store.NewWriter(st, rec, store.WriterOptions{Repository: "owner/repo", Slots: 1, OnSnapshot: srv.Publish})
	if err != nil {
		t.Fatal(err)
	}
	r, err := w.Begin(store.RunSummary{Kind: store.KindIssue, IssueNumber: 77, Slot: 1, Stage: store.StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	r.Status, r.Stage, r.FinishedAt = store.StatusSucceeded, store.StageCompleted, &now
	w.Update(r, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	status := getStatus(t, base)
	if len(status.Active) != 0 || len(status.Recent) != 1 || status.Recent[0].IssueNumber != 77 {
		t.Fatalf("status after writer close = %+v", status)
	}
}
