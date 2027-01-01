package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testnet"
)

func newTestServer(t *testing.T, snap *fleet.Snapshot) *Server {
	t.Helper()
	s := NewServer(testHome, Schedule{}, func(err error) { t.Errorf("warn: %v", err) })
	if snap != nil {
		s.Publish(snap)
	}
	return s
}

func request(s http.Handler, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func readStatus(t *testing.T, s http.Handler) overviewStatus {
	t.Helper()
	var st overviewStatus
	if err := json.Unmarshal(request(s, http.MethodGet, OverviewPath).Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestServerAnswersReadsWithSecurityHeaders(t *testing.T) {
	s := newTestServer(t, snapshot(activeRepository("o/r")))
	for path, contentType := range map[string]string{"/": "text/html; charset=utf-8", OverviewPath: "application/json; charset=utf-8"} {
		get, head := request(s, http.MethodGet, path), request(s, http.MethodHead, path)
		for name, want := range map[string]string{
			"Content-Type":            contentType,
			"Content-Length":          strconv.Itoa(get.Body.Len()),
			"Cache-Control":           "no-store",
			"X-Content-Type-Options":  "nosniff",
			"Referrer-Policy":         "no-referrer",
			"Content-Security-Policy": "default-src 'none'; img-src data:; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
		} {
			if get.Header().Get(name) != want || head.Header().Get(name) != want {
				t.Errorf("%s %s = %q and %q for HEAD, want %q", path, name, get.Header().Get(name), head.Header().Get(name), want)
			}
		}
		if get.Code != http.StatusOK || head.Code != http.StatusOK || get.Body.Len() == 0 || head.Body.Len() != 0 {
			t.Errorf("%s: GET %d with %d bytes, HEAD %d with %d bytes", path, get.Code, get.Body.Len(), head.Code, head.Body.Len())
		}
	}
	if rec := request(s, http.MethodGet, "/missing"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown path = %d", rec.Code)
	}
}

func TestServerRejectsOtherMethods(t *testing.T) {
	s := newTestServer(t, snapshot())
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions, http.MethodTrace, http.MethodConnect} {
		for _, path := range []string{"/", OverviewPath, "/r/o/r/"} {
			if rec := request(s, method, path); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
				t.Errorf("%s %s = %d, Allow %q", method, path, rec.Code, rec.Header().Get("Allow"))
			}
		}
	}
}

func TestServerIsUnavailableBeforeTheFirstSnapshot(t *testing.T) {
	s := newTestServer(t, nil)
	for _, path := range []string{"/", OverviewPath} {
		if rec := request(s, http.MethodGet, path); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s = %d, want 503", path, rec.Code)
		}
	}
}

func TestVersionChangesOnlyWithThePage(t *testing.T) {
	s := newTestServer(t, snapshot(activeRepository("o/r")))
	first := readStatus(t, s)
	requireAll(t, "page", request(s, http.MethodGet, "/").Body.String(),
		`data-instance-id="`+first.InstanceID+`" data-version="1" data-refresh="5000"`)

	later := snapshot(activeRepository("o/r"))
	later.GeneratedAt, later.Repositories[0].HeartbeatAt = now.Add(10*time.Second), now.Add(10*time.Second)
	s.Publish(later)
	if st := readStatus(t, s); st.Version != first.Version || !st.GeneratedAt.Equal(later.GeneratedAt) {
		t.Errorf("a heartbeat gives version %d at %s, want version %d", st.Version, st.GeneratedAt, first.Version)
	}

	later.Repositories = append(later.Repositories, activeRepository("o/new"))
	s.Publish(later)
	if st := readStatus(t, s); st.Version != first.Version+1 || len(st.Repositories) != 2 {
		t.Errorf("a new repository gives %+v", st)
	}
	requireAll(t, "page", request(s, http.MethodGet, "/").Body.String(), `data-version="2"`, `data-repository="o/new"`)
	if other := readStatus(t, newTestServer(t, later)); other.InstanceID == first.InstanceID {
		t.Error("two servers share an instance ID")
	}
}

func TestUptimeMovesOnAnOpenPage(t *testing.T) {
	repo := activeRepository("o/r")
	repo.StartedAt = ptr(now.Add(-25 * time.Minute))
	snap := snapshot(repo)
	s := newTestServer(t, snap)
	first := readStatus(t, s)
	if started := first.Repositories[0].StartedAt; started == nil || !started.Equal(*repo.StartedAt) {
		t.Errorf("started_at = %v, want %v", started, repo.StartedAt)
	}
	requireAll(t, "page", request(s, http.MethodGet, "/").Body.String(), "up 25m<")
	for after, want := range map[time.Duration]uint64{59 * time.Second: first.Version, time.Minute: first.Version + 1} {
		s := newTestServer(t, snap)
		later := snapshot(repo)
		later.GeneratedAt = now.Add(after)
		s.Publish(later)
		if got := readStatus(t, s).Version; got != want {
			t.Errorf("version after %s = %d, want %d", after, got, want)
		}
	}
}

func TestStatusKeepsTheFullFolder(t *testing.T) {
	repo := activeRepository("o/r")
	repo.Folder = testHome + "/projects/r"
	if got := readStatus(t, newTestServer(t, snapshot(repo))).Repositories[0].Folder; got != repo.Folder {
		t.Errorf("folder = %q, want %q", got, repo.Folder)
	}
}

func TestOverviewUpdatesWhenAFactoryStartsStopping(t *testing.T) {
	repo := activeRepository("o/r")
	s := newTestServer(t, snapshot(repo))
	first := readStatus(t, s)
	repo.State, repo.StoppingSince = fleet.StateStopping, ptr(now)
	stopping := snapshot(repo)
	stopping.Summary.Active = 1
	s.Publish(stopping)
	st := readStatus(t, s)
	if st.Version != first.Version+1 || st.Repositories[0].State != fleet.StateStopping || st.Summary.Active != 1 {
		t.Errorf("after the first signal = %+v", st)
	}
	requireAll(t, "page", request(s, http.MethodGet, "/").Body.String(), `data-version="2"`, `<span class="chip is-stopping">`)
}

func TestOverviewUpdatesWhenOnlyAllTimeCostChanges(t *testing.T) {
	repo := activeRepository("o/r")
	s := newTestServer(t, snapshot(repo))
	first := readStatus(t, s)
	repo.AllTimeCostUSD = &store.Metric[float64]{Total: ptr(7.1234), Measured: 2, Eligible: 3}
	s.Publish(snapshot(repo))
	st := readStatus(t, s)
	cost := st.Repositories[0].AllTimeCostUSD
	if st.Version != first.Version+1 || cost == nil || cost.Total == nil || *cost.Total != 7.1234 || cost.Measured != 2 || cost.Eligible != 3 {
		t.Errorf("updated overview = %+v", st)
	}
	requireAll(t, "costs", plainText(row(t, request(s, http.MethodGet, "/").Body.String(), "o/r")), "Cost today $1.50 Cost all time $7.12 2 of 3 steps")
}

func TestStatusKeepsUnknownValuesApartFromZero(t *testing.T) {
	unmeasured := activeRepository("o/unmeasured")
	unmeasured.Today = day(2, nil, 0, 3)
	snap := snapshot(unmeasured, fleet.Repository{Name: "o/broken", State: fleet.StateUnknown})
	snap.Summary.Cost = fleet.CostSummary{Steps: store.Metric[float64]{Eligible: 3}, UnmeasuredRepositories: 2}
	st := readStatus(t, newTestServer(t, snap))
	if st.Summary.Cost.USD.Total != nil || st.Repositories[0].Today.CostUSD.Total != nil {
		t.Errorf("unknown cost reads as a value: %+v", st)
	}
	if broken := st.Repositories[1]; broken.Today != nil || broken.HeartbeatAt != nil || broken.State != fleet.StateUnknown {
		t.Errorf("unreadable repository = %+v", broken)
	}
	requireAll(t, "status", request(newTestServer(t, snapshot()), http.MethodGet, OverviewPath).Body.String(), `"repositories":[]`, `"provider_limits":[]`)
}

func TestPageScriptKeepsViewStateAndRecovers(t *testing.T) {
	data, err := pageFiles.ReadFile("hub.js")
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	swap := block(t, script, "function swap(html){", "\n  }\n")
	reloadPath := `var next=new DOMParser().parseFromString(html,"text/html"),view=next.getElementById("view"),data=next.body.dataset; ` +
		`if(!view||!data.instanceId||!data.version||!data.assets){throw new Error("Invalid page");} ` +
		`if(data.assets!==live.assets){ reloading=true; window.location.reload(); return; }`
	if got := strings.Join(strings.Fields(block(t, script, "function swap(html){", "applyFilter(view);")), " "); got != reloadPath {
		t.Errorf("swap must only validate and reload before it changes the page:\n got %s\nwant %s", got, reloadPath)
	}
	last := -1
	for _, step := range []string{`!data.version||!data.assets){throw new Error("Invalid page");}`, "if(data.assets!==live.assets){", "reloading=true;", "window.location.reload();", "return;", "applyFilter(view);", "localize(view);", "current.replaceWith(view);", "target.focus({preventScroll:true});", "window.scrollTo(left,top);", "Object.assign(live,data);"} {
		i := strings.Index(swap, step)
		if i <= last {
			t.Errorf("swap step %q is missing or out of order", step)
		}
		last = i
	}
	poll := block(t, script, "async function poll(){", "\n  }\n")
	requireAll(t, "poll", poll, "fetch(live.status+window.location.search,options)", "fetch(live.page+window.location.search,options)", "status.instance_id!==live.instanceId", "connection(true);", "schedule();")
	if strings.Count(script, "location.reload") != 1 {
		t.Error("the page must reload only when its assets change")
	}
	overview := request(newTestServer(t, snapshot()), http.MethodGet, "/").Body.String()
	requireAll(t, "overview", overview, `data-status="`+strings.TrimPrefix(OverviewPath, "/")+`" data-page="./"`)
	requireAll(t, "script", script, "var every=reloading?60000:parseInt(live.refresh,10);")
}

func TestOverviewNamesItsAssets(t *testing.T) {
	if assetFingerprint != panel.AssetFingerprint(panel.Files, pageFiles) || assetFingerprint == panel.AssetFingerprint(pageFiles) {
		t.Error("the fingerprint does not cover the shared and overview assets")
	}
	for restart := 0; restart < 2; restart++ {
		s := newTestServer(t, snapshot(activeRepository("o/r")))
		requireAll(t, "page", request(s, http.MethodGet, "/").Body.String(), `data-refresh="5000" data-assets="`+assetFingerprint+`">`)
	}
}

func TestServeStopsWithItsContext(t *testing.T) {
	testnet.RequireLoopback(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- newTestServer(t, snapshot(activeRepository("o/r"))).Serve(ctx, listener) }()

	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Get("http://" + listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || !strings.Contains(string(body), "o/r") {
		t.Errorf("page = %d bytes, %v", len(body), err)
	}
	client.CloseIdleConnections()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not stop with its context")
	}
	if conn, err := net.Dial("tcp", listener.Addr().String()); err == nil {
		_ = conn.Close()
		t.Error("the port is still open")
	}
}

func TestServeStopsWithASilentClient(t *testing.T) {
	testnet.RequireLoopback(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := newTestServer(t, snapshot())
	s.timeouts.stop = 50 * time.Millisecond
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, listener) }()

	silent, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = silent.Close() }()
	if code := rawRequest(t, listener.Addr().String(), "OPTIONS * HTTP/1.1"); code != http.StatusMethodNotAllowed {
		t.Errorf("OPTIONS * = %d, want 405", code)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a silent client keeps the server open")
	}
}

func TestServeDropsClientsThatStall(t *testing.T) {
	testnet.RequireLoopback(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := newTestServer(t, snapshot(activeRepository("o/r")))
	s.timeouts.read, s.timeouts.idle = 200*time.Millisecond, 200*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, listener) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	for name, header := range map[string]string{"idle connection": "", "missing body": "Content-Length: 10\r\n"} {
		conn, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: hub\r\n"+header+"\r\n"); err != nil {
			t.Fatal(err)
		}
		if answer, err := io.ReadAll(conn); err != nil || !strings.HasPrefix(string(answer), "HTTP/1.1 200 OK") {
			t.Errorf("%s: %.80q, %v, want an answer and a closed connection", name, answer, err)
		}
		_ = conn.Close()
	}
}

func rawRequest(t *testing.T, addr, line string) int {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, line+"\r\nHost: hub\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	return response.StatusCode
}

func TestServeReportsAClosedListener(t *testing.T) {
	testnet.RequireLoopback(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := newTestServer(t, nil).Serve(context.Background(), listener); err == nil {
		t.Error("want an error for a listener that cannot accept")
	}
}

func TestStatusReportsWorkOutsideSlots(t *testing.T) {
	repo := activeRepository("o/r")
	repo.Outside = []fleet.OutsideWork{{Kind: store.KindArchive, WaitingMerge: true}}
	snap := snapshot(repo, activeRepository("o/plain"))
	snap.Summary.Outside = repo.Outside
	body := request(newTestServer(t, snap), http.MethodGet, OverviewPath).Body.String()
	requireAll(t, "status", body, `"outside_slots":1,`, `"outside_slots":[{"kind":"archive","waiting_merge":true}]`, `"outside_slots":[]`)
}
