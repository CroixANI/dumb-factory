package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dumb-factory/internal/panel"
)

func liveResponse(t *testing.T, s *Server, path string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s returned %d", path, rec.Code)
	}
	return rec.Body.String()
}

func liveInstance(t *testing.T, s *Server, repository string) string {
	t.Helper()
	var st struct {
		InstanceID string `json:"instance_id"`
		Repository string `json:"repository"`
		Version    uint64 `json:"version"`
	}
	if err := json.Unmarshal([]byte(liveResponse(t, s, StatusPath)), &st); err != nil {
		t.Fatal(err)
	}
	if st.InstanceID == "" || st.Repository != repository || st.Version != s.Version() {
		t.Fatalf("unexpected status identity: %+v", st)
	}
	page := liveResponse(t, s, "/")
	for _, want := range []string{
		`data-instance-id="` + st.InstanceID + `"`,
		`data-repository="` + repository + `"`,
		fmt.Sprintf(`data-version="%d"`, st.Version),
		"<title>dumb-factory · " + repository + "</title>",
		"<h1>" + repository + "</h1>",
		`data-assets="` + assetFingerprint + `"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("live page missing %q", want)
		}
	}
	return st.InstanceID
}

func TestLiveInstanceSurvivesPublishButChangesOnRestart(t *testing.T) {
	const repo = "owner/first"
	s := NewServer(ServerOptions{Repository: repo})
	id := liveInstance(t, s, repo)
	s.Publish(activeSnap(1, t0))
	if liveInstance(t, s, repo) != id {
		t.Fatal("publish changed the server identity")
	}
	for _, repository := range []string{repo, "owner/second"} {
		next := NewServer(ServerOptions{Repository: repository})
		next.Publish(activeSnap(2, t0))
		if next.Version() != s.Version() || liveInstance(t, next, repository) == id {
			t.Errorf("restart with %s did not distinguish equal versions", repository)
		}
	}
	published := s.Version()
	s.SetProviders([]ProviderPause{{Provider: "claude", Paused: true, ObservedAt: t0, Slots: []int{1}}})
	if s.Version() <= published {
		t.Fatalf("SetProviders kept version %d, want above %d", s.Version(), published)
	}
	if liveInstance(t, s, repo) != id {
		t.Fatal("SetProviders changed the server identity")
	}
}

func TestOfflinePageExcludesLivePolling(t *testing.T) {
	page := render(t, Input{Repository: "owner/repo"})
	for _, live := range []string{"data-live", "data-refresh", "data-instance-id", "data-repository", "data-version", "data-assets", "location.reload", "fetch(", "AbortController", "setTimeout", "setInterval"} {
		if strings.Contains(page, live) {
			t.Errorf("offline page contains %q", live)
		}
	}
}

func TestLivePageRefreshesRepositoryAndSnapshotTogether(t *testing.T) {
	page := liveResponse(t, NewServer(ServerOptions{}), "/")
	for _, want := range []string{
		"st.instance_id!==live.instanceId", "st.repository!==live.repository", "String(st.version)!==live.version",
		`document.getElementById("view").replaceWith(next)`,
		`document.querySelector("header h1").textContent=heading.textContent`,
		`document.getElementById("data-change").replaceWith(changed)`,
		"document.title=doc.title", "Object.assign(live,data)",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("live refresh missing %q", want)
		}
	}
}

func TestLivePollDeadlineCoversBothResponseBodies(t *testing.T) {
	page := liveResponse(t, NewServer(ServerOptions{}), "/")
	for _, step := range []string{
		"new AbortController()", "setTimeout(function(){controller.abort();},10000)", "signal:controller.signal",
		`await fetch("api/status",options)`, "await response.json()",
		`await fetch("./",options)`, "swap(await page.text())",
		"lastGood=new Date();", "connection(false);", "catch(err){", "controller.abort();", "connection(true);",
		"finally", "clearTimeout(timeout)", "schedule()",
	} {
		var found bool
		_, page, found = strings.Cut(page, step)
		if !found {
			t.Fatalf("poll missing or out of order: %q", step)
		}
	}
}

func TestLivePageReloadsWhenItsAssetsChange(t *testing.T) {
	if assetFingerprint != panel.AssetFingerprint(panel.Files, pageFiles) || assetFingerprint == panel.AssetFingerprint(pageFiles) {
		t.Error("the fingerprint does not cover the shared and dashboard assets")
	}
	script := pageAsset(t, "live.js")
	requireAll(t, "live.js", script,
		"var every=reloading?60000:parseInt(live.refresh,10);",
		`!data.version||!data.assets){`)
	swap := between(t, script, "function swap(html){", "function schedule(){")
	reloadPath := `var doc=new DOMParser().parseFromString(html,"text/html"); ` +
		`var next=doc.getElementById("view"),heading=doc.querySelector("header h1"),changed=doc.getElementById("data-change"),data=doc.body.dataset; ` +
		`if(!next||!heading||!changed||!doc.title||!data.instanceId||data.repository===undefined||!data.version||!data.assets){ ` +
		`throw new Error("Invalid dashboard"); } ` +
		`if(data.assets!==live.assets){ reloading=true; window.location.reload(); return; }`
	if got := strings.Join(strings.Fields(between(t, script, "function swap(html){", "keepExpanded(next);")), " "); got != reloadPath {
		t.Errorf("swap must only validate and reload before it changes the page:\n got %s\nwant %s", got, reloadPath)
	}
	for _, step := range []string{
		`throw new Error("Invalid dashboard");`,
		"if(data.assets!==live.assets){", "reloading=true;", "window.location.reload();", "return;",
		"keepExpanded(next);", `document.getElementById("view").replaceWith(next);`,
	} {
		var found bool
		if _, swap, found = strings.Cut(swap, step); !found {
			t.Fatalf("swap step %q is missing or out of order", step)
		}
	}
}
