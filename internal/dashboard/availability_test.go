package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func serve(t *testing.T, s *Server, path string) []byte {
	t.Helper()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d", path, rec.Code)
	}
	return rec.Body.Bytes()
}

func statusBody(t *testing.T, body []byte) Status {
	t.Helper()
	var st Status
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatalf("decode status: %v\n%s", err, body)
	}
	return st
}

func providerStatus(t *testing.T, st Status, provider string) ProviderStatus {
	t.Helper()
	for _, p := range st.Providers {
		if p.Provider == provider {
			return p
		}
	}
	t.Fatalf("provider %q missing from %+v", provider, st.Providers)
	return ProviderStatus{}
}

func availabilitySnap(generated, updated time.Time) *store.Snapshot {
	snap := activeSnap(7, generated)
	snap.Active[0].CycleID = "cycle-7"
	snap.UpdatedAt = updated
	seen := updated.Add(-time.Minute)
	snap.Availability = []store.ProviderAvailability{
		{Provider: "antigravity", Status: store.ProviderUnknown, Slots: []int{}, Cycles: []string{}},
		{Provider: "claude", Status: store.ProviderAvailable, ObservedAt: &seen, Slots: []int{}, Cycles: []string{}},
		{Provider: "codex", Status: store.ProviderAvailable, ObservedAt: &seen, Slots: []int{}, Cycles: []string{}},
	}
	return snap
}

func TestStatusSeparatesLastCheckFromLastDataChange(t *testing.T) {
	s := NewServer(ServerOptions{Repository: "owner/repo", Warn: func(err error) { t.Errorf("warn: %v", err) }})
	changed := t0.Add(-time.Hour)
	s.Publish(availabilitySnap(t0, changed))

	first, again := serve(t, s, StatusPath), serve(t, s, StatusPath)
	if !bytes.Equal(first, again) {
		t.Fatalf("an unchanged poll changed the status:\n%s\n%s", first, again)
	}
	st := statusBody(t, first)
	if st.UpdatedAt == nil || !st.UpdatedAt.Equal(changed) || st.GeneratedAt == nil || !st.GeneratedAt.Equal(t0) {
		t.Fatalf("times = generated %v, updated %v; want %v and %v", st.GeneratedAt, st.UpdatedAt, t0, changed)
	}

	checked := t0.Add(time.Minute)
	s.Publish(availabilitySnap(checked, changed))
	next := statusBody(t, serve(t, s, StatusPath))
	if next.GeneratedAt == nil || !next.GeneratedAt.Equal(checked) || next.UpdatedAt == nil || !next.UpdatedAt.Equal(changed) {
		t.Errorf("republished snapshot = generated %v, updated %v; want the check to advance and the change to stay at %v", next.GeneratedAt, next.UpdatedAt, changed)
	}

	paused := t0.Add(2 * time.Minute)
	s.SetProviders([]ProviderPause{{Provider: "claude", Paused: true, Reason: "usage_limit", ObservedAt: paused, NextAttempt: paused.Add(time.Hour), Slots: []int{1}, Runs: []string{"run-7"}}})
	moved := statusBody(t, serve(t, s, StatusPath))
	if moved.UpdatedAt == nil || !moved.UpdatedAt.Equal(paused) {
		t.Errorf("a pause transition left the last data change at %v, want %v", moved.UpdatedAt, paused)
	}
}

func TestStatusReportsPausedAvailableAndUnknownProviders(t *testing.T) {
	s := NewServer(ServerOptions{Warn: func(err error) { t.Errorf("warn: %v", err) }})
	s.Publish(availabilitySnap(t0, t0))
	next := t0.Add(time.Hour)
	s.SetProviders([]ProviderPause{{Provider: "claude", Paused: true, Reason: "usage_limit", ObservedAt: t0, NextAttempt: next, ResetAt: next, Slots: []int{1}, Runs: []string{"run-7"}}})

	st := statusBody(t, serve(t, s, StatusPath))
	var names []string
	for _, p := range st.Providers {
		names = append(names, p.Provider)
	}
	if !reflect.DeepEqual(names, []string{"antigravity", "claude", "codex"}) {
		t.Fatalf("providers = %v, want every configured provider once in order", names)
	}
	claude := providerStatus(t, st, "claude")
	if claude.Status != store.ProviderPaused || claude.ReasonCode != store.PauseReasonQuota || claude.Reason != "usage_limit" ||
		!reflect.DeepEqual(claude.Slots, []int{1}) || !reflect.DeepEqual(claude.Cycles, []string{"cycle-7"}) || claude.NextAttempt == nil {
		t.Errorf("claude = %+v, want a quota pause for slot 1 and cycle-7", claude)
	}
	if codex := providerStatus(t, st, "codex"); codex.Status != store.ProviderAvailable || codex.ObservedAt == nil || codex.ReasonCode != "" || codex.NextAttempt != nil {
		t.Errorf("codex = %+v, want available", codex)
	}
	unknown := providerStatus(t, st, "antigravity")
	if unknown.Status != store.ProviderUnknown || unknown.ObservedAt != nil || unknown.Slots == nil || unknown.Cycles == nil {
		t.Errorf("antigravity = %+v, want unknown with empty lists", unknown)
	}
	if len(st.Active) != 1 || st.Active[0].Status != store.StatusRunning || st.Tasks.Counts.Failed != 0 {
		t.Errorf("a pause changed the task state: %+v", st.Active)
	}

	page := string(serve(t, s, "/"))
	for _, want := range []string{
		`data-provider="claude" data-status="paused" data-reason="quota"`,
		"affected cycles: cycle-7",
		`data-provider="codex" data-status="available"`,
		`data-provider="antigravity" data-status="unknown"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page missing %q", want)
		}
	}
}

func TestStatusUsesSnapshotPauseWithoutLiveNotice(t *testing.T) {
	snap := activeSnap(9, t0)
	observed, next := t0.Add(-time.Minute), t0.Add(time.Hour)
	snap.Availability = []store.ProviderAvailability{{
		Provider: "codex", Status: store.ProviderProbing, Reason: "authentication", ReasonCode: store.PauseReasonAuthentication,
		ObservedAt: &observed, NextAttempt: &next, Slots: []int{1}, Cycles: []string{"cycle-9"},
	}}
	st := newStatus(Input{Snapshot: snap, HistoryLimit: DefaultHistoryLimit}, "id", 1)
	codex := providerStatus(t, st, "codex")
	if codex.Status != store.ProviderProbing || codex.ReasonCode != store.PauseReasonAuthentication || codex.NextAttempt == nil || !reflect.DeepEqual(codex.Cycles, []string{"cycle-9"}) {
		t.Errorf("codex = %+v, want the snapshot probe", codex)
	}
	if st.UpdatedAt != nil {
		t.Errorf("updated_at = %v, want it absent without a known data change", st.UpdatedAt)
	}
}

func TestOfflineReportFreezesTimestamps(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	st := NewStatic(path, StaticOptions{Repository: "owner/repo", Warn: func(err error) { t.Errorf("warn: %v", err) }})
	changed := t0.Add(-time.Hour)
	snap := availabilitySnap(t0, changed)
	if err := st.Write(snap); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	page := string(first)
	for _, want := range []string{
		`data-updated="` + changed.Format(time.RFC3339) + `"`,
		`<span class="label">Last data change</span><time datetime="` + changed.Format(time.RFC3339) + `">`,
		"Static snapshot observed at",
		`data-provider="antigravity" data-status="unknown"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("offline report missing %q", want)
		}
	}
	for _, unwanted := range []string{`id="conn"`, "data-deadline=", `fetch("api/status"`} {
		if strings.Contains(page, unwanted) {
			t.Errorf("offline report contains live element %q", unwanted)
		}
	}

	time.Sleep(10 * time.Millisecond)
	if err := st.Write(snap); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Error("rewriting the same snapshot changed the offline report")
	}

	empty := filepath.Join(t.TempDir(), FileName)
	if err := WriteFile(empty, Input{}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(empty)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `data-updated=""`) || !strings.Contains(string(body), `<span class="label">Last data change</span><span class="unknown">unknown</span>`) {
		t.Errorf("report without a snapshot does not mark the last data change unknown")
	}
}
