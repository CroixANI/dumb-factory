package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/dashboard"
	"dumb-factory/internal/fleet"
	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testnet"
)

const savedReport = "<!DOCTYPE html><title>saved report</title>"

func writeReport(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), store.ReportFileName)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func dashboardAt(t *testing.T, addr string) fleet.Repository {
	t.Helper()
	repo := activeRepository("o/r")
	repo.DashboardAddr, repo.ReportPath = addr, writeReport(t, savedReport)
	return repo
}

func startDashboard(t *testing.T, repository string) (*dashboard.Server, string) {
	t.Helper()
	testnet.RequireLoopback(t)
	live := dashboard.NewServer(dashboard.ServerOptions{Repository: repository, Slots: 1})
	if err := live.Start("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopDashboard(t, live) })
	return live, live.Addr().String()
}

func stopDashboard(t *testing.T, live *dashboard.Server) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := live.Shutdown(ctx); err != nil {
		t.Error(err)
	}
}

func startProgram(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	testnet.RequireLoopback(t)
	program := httptest.NewServer(handler)
	t.Cleanup(program.Close)
	return program.Listener.Addr().String()
}

func liveIdentity(t *testing.T, s http.Handler) dashboard.Status {
	t.Helper()
	rec := request(s, http.MethodGet, "/r/o/r/api/status")
	var status dashboard.Status
	if err := json.Unmarshal(rec.Body.Bytes(), &status); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("status = %d, %v: %s", rec.Code, err, rec.Body)
	}
	return status
}

func expectSavedReport(t *testing.T, s http.Handler) {
	t.Helper()
	if rec := request(s, http.MethodGet, "/r/o/r/"); rec.Code != http.StatusOK || rec.Body.String() != savedReport {
		t.Errorf("page = %d %.200q, want the saved report", rec.Code, rec.Body)
	}
	if rec := request(s, http.MethodGet, "/r/o/r/api/status"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", rec.Code)
	}
}

func TestLiveDashboardOpensAndUpdatesUnderItsPrefix(t *testing.T) {
	live, addr := startDashboard(t, "O/R")
	s := newTestServer(t, snapshot(dashboardAt(t, addr)))
	first := liveIdentity(t, s)
	page := request(s, http.MethodGet, "/r/o/r/")
	requireAll(t, "page", page.Body.String(),
		fmt.Sprintf(`data-instance-id="%s" data-repository="O/R" data-version="%d"`, first.InstanceID, first.Version),
		`fetch("api/status",options)`, `fetch("./",options)`)
	if page.Code != http.StatusOK || page.Header().Get("Content-Type") != htmlContent || page.Header().Get("Content-Security-Policy") != panel.ContentSecurityPolicy {
		t.Errorf("page = %d with %v", page.Code, page.Header())
	}

	live.Publish(&store.Snapshot{})
	second := liveIdentity(t, s)
	if second.InstanceID != first.InstanceID || second.Version <= first.Version {
		t.Errorf("after an update version %d follows %d", second.Version, first.Version)
	}
	requireAll(t, "page", request(s, http.MethodGet, "/r/O/R/").Body.String(), fmt.Sprintf(`data-version="%d"`, second.Version))

	for _, path := range []string{"/r/o/r/", "/r/o/r/api/status"} {
		head := request(s, http.MethodHead, path)
		if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("Content-Length") == "0" {
			t.Errorf("HEAD %s = %d with %d bytes and %v", path, head.Code, head.Body.Len(), head.Header())
		}
	}
}

func TestOpenPageLosesItsConnectionWhenTheFactoryStops(t *testing.T) {
	live, addr := startDashboard(t, "o/r")
	repo := dashboardAt(t, addr)
	s := newTestServer(t, snapshot(repo))
	liveIdentity(t, s)

	stopDashboard(t, live)
	expectSavedReport(t, s)

	repo.State = fleet.StateStopped
	s.Publish(snapshot(repo))
	expectSavedReport(t, s)

	_, addr = startDashboard(t, "o/r")
	repo.State, repo.DashboardAddr = fleet.StateActive, addr
	s.Publish(snapshot(repo))
	liveIdentity(t, s)
}

func TestStoppingFactoryKeepsItsLiveDashboard(t *testing.T) {
	live, addr := startDashboard(t, "o/r")
	repo := dashboardAt(t, addr)
	s := newTestServer(t, snapshot(repo))
	first := liveIdentity(t, s)

	since := now.Add(-time.Minute)
	repo.State, repo.StoppingSince = fleet.StateStopping, &since
	s.Publish(snapshot(repo))
	live.Publish(&store.Snapshot{GeneratedAt: now, Status: store.ProcessDraining, DrainingSince: &since})
	status := liveIdentity(t, s)
	if status.InstanceID != first.InstanceID || status.Version <= first.Version || status.Factory != store.ProcessDraining || status.Draining == nil || !status.Draining.Equal(since) {
		t.Errorf("live status of a stopping factory = %+v", status)
	}
	page := request(s, http.MethodGet, "/r/o/r/")
	requireAll(t, "page", page.Body.String(), `data-factory-state="stopping"`, fmt.Sprintf(`data-version="%d"`, status.Version))
	if st := readStatus(t, s).Repositories[0]; st.State != fleet.StateStopping || st.StoppingSince == nil || !st.StoppingSince.Equal(since) {
		t.Errorf("overview status = %+v", st)
	}
}

func TestInactiveFactoryIsNotContacted(t *testing.T) {
	addr := startProgram(t, func(_ http.ResponseWriter, r *http.Request) { t.Errorf("the hub sent %s %s", r.Method, r.URL) })
	for _, state := range []fleet.State{fleet.StateStopped, fleet.StateNoSignal, fleet.StateUnknown} {
		repo := dashboardAt(t, addr)
		repo.State = state
		expectSavedReport(t, newTestServer(t, snapshot(repo)))
	}
	expectSavedReport(t, newTestServer(t, snapshot(dashboardAt(t, ""))))
}

func TestForeignProgramIsDiscarded(t *testing.T) {
	const own = `{"repository":"o/r"}`
	answer := func(code int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(panel.VersionHeader, "1")
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		}
	}
	_, dashboardAddr := startDashboard(t, "o/r")
	for name, handler := range map[string]http.HandlerFunc{
		"other repository":  answer(http.StatusOK, `{"repository":"o/other"}`),
		"no repository":     answer(http.StatusOK, `{}`),
		"other JSON":        answer(http.StatusOK, `["o/r"]`),
		"HTML":              answer(http.StatusOK, `<title>foreign</title>`),
		"error":             answer(http.StatusInternalServerError, own),
		"no version header": func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, own) },
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://"+dashboardAddr+r.URL.Path, http.StatusFound)
		},
		"broken body": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(panel.VersionHeader, "1")
			w.Header().Set("Content-Length", "1000")
			_, _ = io.WriteString(w, own)
		},
	} {
		t.Run(name, func(t *testing.T) {
			expectSavedReport(t, newTestServer(t, snapshot(dashboardAt(t, startProgram(t, handler)))))
		})
	}
}

func TestPageOfAProgramThatTookThePortIsDiscarded(t *testing.T) {
	own := dashboard.NewServer(dashboard.ServerOptions{Repository: "o/r"}).Handler()
	for name, other := range map[string]http.Handler{
		"other factory": dashboard.NewServer(dashboard.ServerOptions{Repository: "o/other"}).Handler(),
		"other program": http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(panel.VersionHeader, "1")
			_, _ = io.WriteString(w, `<body class="foreign">`)
		}),
		"no version header": http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `<body data-repository="o/r">`)
		}),
	} {
		t.Run(name, func(t *testing.T) {
			addr := startProgram(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == panel.StatusPath {
					own.ServeHTTP(w, r)
					return
				}
				other.ServeHTTP(w, r)
			})
			rec := request(newTestServer(t, snapshot(dashboardAt(t, addr))), http.MethodGet, "/r/o/r/")
			if rec.Body.String() != savedReport {
				t.Errorf("page = %.200q, want the saved report", rec.Body)
			}
		})
	}
}

func TestSilentProgramDoesNotHoldThePage(t *testing.T) {
	testnet.RequireLoopback(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	s := newTestServer(t, snapshot(dashboardAt(t, listener.Addr().String())))
	s.factories.timeout = 50 * time.Millisecond
	expectSavedReport(t, s)
}

func TestNothingOfTheClientOrTheFactoryIsForwarded(t *testing.T) {
	var mu sync.Mutex
	var received []string
	addr := startProgram(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		received = append(received, r.Method+" "+r.URL.String())
		for name := range r.Header {
			if name != "User-Agent" {
				t.Errorf("the factory received the header %s", name)
			}
		}
		mu.Unlock()
		w.Header().Set(panel.VersionHeader, "1")
		w.Header().Set("Set-Cookie", "session=factory")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = io.WriteString(w, `{"repository":"o/r"}`)
	})
	s := newTestServer(t, snapshot(dashboardAt(t, addr)))
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodDelete} {
		r := httptest.NewRequest(method, "/r/o/r/api/status?token=client", strings.NewReader("client"))
		for _, name := range []string{"Cookie", "Authorization", "Proxy-Authorization", "X-Forwarded-For", "Referer", "Upgrade"} {
			r.Header.Set(name, "client")
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, r)
		if rec.Header().Get("Set-Cookie") != "" || rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%s passes on the factory headers %v", method, rec.Header())
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(received, ", "); got != "GET /api/status, GET /api/status" {
		t.Errorf("the factory received %s", got)
	}
}

func TestDialAddressIsALocalLiteralAddress(t *testing.T) {
	client := newFactoryClient()
	client.localAddrs = func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.IPv4(192, 168, 1, 5), Mask: net.CIDRMask(24, 32)},
			&net.IPNet{IP: net.ParseIP("fe80::1"), Mask: net.CIDRMask(64, 128)},
			&net.IPNet{IP: net.ParseIP("fd00::1"), Mask: net.CIDRMask(64, 128)},
		}, nil
	}
	for recorded, want := range map[string]string{
		"127.0.0.1:8080":          "127.0.0.1:8080",
		"192.168.1.5:80":          "192.168.1.5:80",
		"[::1]:8080":              "[::1]:8080",
		"[fe80::1%eth0]:8080":     "",
		"[::ffff:192.168.1.5]:80": "192.168.1.5:80",
		"[fe80::1]:8080":          "",
		"[fd00::1]:8080":          "[fd00::1]:8080",
		"192.168.1.6:80":          "",
		"203.0.113.1:80":          "",
		"169.254.169.254:80":      "",
		"[2001:db8::1]:80":        "",
		"0.0.0.0:8080":            "127.0.0.1:8080",
		"[::]:8080":               "[::1]:8080",
		"[::%eth0]:8080":          "",
		"[::ffff:0.0.0.0]:8080":   "127.0.0.1:8080",
		"[::ffff:127.0.0.1]:8080": "127.0.0.1:8080",
		"":                        "",
		":8080":                   "",
		"127.0.0.1":               "",
		"127.0.0.1:0":             "",
		"127.0.0.1:99999":         "",
		"localhost:8080":          "",
		"example.com:80":          "",
		"127.0.0.1:80/path":       "",
		"user@127.0.0.1:80":       "",
	} {
		address, err := client.dialAddress(recorded)
		if got := address.String(); (err == nil) != (want != "") || err == nil && got != want {
			t.Errorf("dialAddress(%q) = %s, %v, want %q", recorded, got, err, want)
		}
	}
	client.localAddrs = func() ([]net.Addr, error) { return nil, errors.New("no interfaces") }
	if address, err := client.dialAddress("192.168.1.5:80"); err == nil {
		t.Errorf("without interface addresses the hub dials %s", address)
	}
	if _, err := client.dialAddress("127.0.0.1:80"); err != nil {
		t.Error(err)
	}
}

func TestUnspecifiedAddressIsReachedOnLoopback(t *testing.T) {
	_, addr := startDashboard(t, "o/r")
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	liveIdentity(t, newTestServer(t, snapshot(dashboardAt(t, "0.0.0.0:"+port))))
}

func TestSavedReportStates(t *testing.T) {
	large := strings.Repeat("a", 3<<20)
	for name, tc := range map[string]struct {
		path  string
		code  int
		body  string
		warns int
	}{
		"larger than a state file": {writeReport(t, large), http.StatusOK, large, 0},
		"missing":                  {filepath.Join(t.TempDir(), store.ReportFileName), http.StatusNotFound, "the factory has not saved a dashboard yet\n", 0},
		"not a file":               {t.TempDir(), http.StatusServiceUnavailable, "the saved dashboard cannot be read\n", 1},
	} {
		t.Run(name, func(t *testing.T) {
			warns := 0
			s := NewServer(testHome, Schedule{}, func(error) { warns++ })
			s.Publish(snapshot(fleet.Repository{Name: "o/r", State: fleet.StateStopped, ReportPath: tc.path}))
			rec := request(s, http.MethodGet, "/r/o/r/")
			if rec.Code != tc.code || rec.Body.String() != tc.body || warns != tc.warns {
				t.Errorf("page = %d %.80q with %d warnings", rec.Code, rec.Body, warns)
			}
		})
	}
}

func TestOnlyListedRepositoriesAreServed(t *testing.T) {
	root := t.TempDir()
	report := func(name string) string {
		path := filepath.Join(root, filepath.FromSlash(name), store.ReportFileName)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("report of "+name), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	report("o/unlisted")
	report(".")
	s := newTestServer(t, snapshot(fleet.Repository{Name: "o/r", State: fleet.StateStopped, ReportPath: report("o/r")}))
	for _, path := range []string{
		"/r", "/r/", "/r/o", "/r/o/", "/r//", "/r//r/", "/r/o//", "/r/o/unlisted/", "/r/o/unlisted/api/status",
		"/r/o/../", "/r/../o/r/", "/r/o/r/../unlisted/", "/r/o/r/../../../", "/r/o/r/dashboard.html", "/r/o/r/state.json",
		"/r/o/r//", "/r/o/r/./", "/r/o/r/api/", "/r/o/r/api/status/", "/r/o/r/api/overview",
		"/r/o/%2e%2e/", "/r/%2e%2e/o/r/", "/r/o/r/%2e%2e/unlisted/", "/r/o/..%2funlisted/", `/r/o/..%5cunlisted/`, "/r/o/r%00/", "/r/o/r%2F", "/r/o%2Fr/", "/r/o/r/api%2Fstatus", "/r%2Fo/r/",
	} {
		if rec := request(s, http.MethodGet, path); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "report") {
			t.Errorf("%s = %d %q, want 404", path, rec.Code, rec.Body)
		}
	}
	if body := request(s, http.MethodGet, "/r/o/r/").Body.String(); body != "report of o/r" {
		t.Errorf("listed repository = %q", body)
	}
	s.Publish(snapshot())
	if rec := request(s, http.MethodGet, "/r/o/r/"); rec.Code != http.StatusNotFound {
		t.Errorf("removed repository = %d", rec.Code)
	}
	if rec := request(newTestServer(t, nil), http.MethodGet, "/r/o/r/"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("before the first scan = %d", rec.Code)
	}
}

func TestClientThatStopsReadingIsDropped(t *testing.T) {
	testnet.RequireLoopback(t)
	const size = 48 << 20
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener = smallSendBufferListener{listener}
	s := newTestServer(t, nil)
	s.state.Store(&overviewState{html: bytes.Repeat([]byte("a"), size)})
	s.timeouts.write = time.Second
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, listener) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: dialWithSmallReceiveBuffer}}
	response, err := client.Get("http://" + listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	time.Sleep(s.timeouts.write + 200*time.Millisecond)
	if n, err := io.Copy(io.Discard, response.Body); err == nil || n >= size {
		t.Errorf("a client that stopped reading still received %d bytes, %v", n, err)
	}
}

const smallSocketBuffer = 64 << 10

type smallSendBufferListener struct{ net.Listener }

func (l smallSendBufferListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if err := conn.(*net.TCPConn).SetWriteBuffer(smallSocketBuffer); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func dialWithSmallReceiveBuffer(ctx context.Context, network, address string) (net.Conn, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	if err := conn.(*net.TCPConn).SetReadBuffer(smallSocketBuffer); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func TestRepositoryAddressGainsItsTrailingSlash(t *testing.T) {
	s := newTestServer(t, snapshot(activeRepository("o/r.x")))
	rec := request(s, http.MethodGet, "/r/O/R.x")
	base := url.URL{Scheme: "http", Host: "hub", Path: "/r/O/R.x"}
	target, err := base.Parse(rec.Header().Get("Location"))
	if err != nil || rec.Code != http.StatusTemporaryRedirect || target.String() != "http://hub/r/O/r.x/" {
		t.Errorf("redirect = %d to %v, %v", rec.Code, target, err)
	}
}

func TestRowsLinkToTheirDashboards(t *testing.T) {
	page := render(t, snapshot(activeRepository("o/first"), activeRepository("o-2/se_cond.js")))
	for _, name := range []string{"o/first", "o-2/se_cond.js"} {
		requireAll(t, "row", row(t, page, name), `<a id="repo-`+name+`" href="r/`+name+`/"><strong class="mono">`+name+`</strong> <span class="note" title="/work/`+name+`">/work/`+name+`</span></a>`)
		if n := strings.Count(row(t, page, name), "<a "); n != 1 {
			t.Errorf("links in the row of %s = %d, want 1", name, n)
		}
	}
}
