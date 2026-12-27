package dashboard

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func compareStatusContract(t *testing.T, body []byte, golden string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", golden))
	if err != nil {
		t.Fatal(err)
	}
	var want, got, aggregates map[string]json.RawMessage
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(got["aggregates"], &aggregates); err != nil {
		t.Fatal(err)
	}
	got["last_7_days"] = aggregates["last_7_days"]
	for name, raw := range want {
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			t.Fatal(err)
		}
		if string(got[name]) != compact.String() {
			t.Errorf("%s =\n%s\nwant\n%s", name, got[name], compact.String())
		}
	}
}

func contractInput() Input {
	next := t0.Add(time.Hour)
	used, escalated := 12.0, 1
	snap := activeSnap(7, t0)
	snap.Active[0].CycleID = "cycle-7"
	snap.ProviderLimits = []store.ProviderLimits{{
		Provider: "antigravity", Group: "gemini", Label: "Gemini", Source: "agy_usage", ObservedAt: t0,
		Windows: []store.LimitWindow{
			{Kind: store.LimitWindow5h, UsedPercent: &used, DurationSeconds: store.LimitWindow5hSeconds, ResetsAt: &next},
			{Kind: store.LimitWindowWeekly, DurationSeconds: store.LimitWindowWeeklySeconds},
		},
	}}
	snap.Availability = []store.ProviderAvailability{{Provider: "codex", Groups: []string{"gpt"}, Status: store.ProviderAvailable}}
	snap.Aggregates.Last7Days = &store.UsageWindow{
		From: "2026-12-12", To: "2026-12-18",
		ByProvider: []store.KeyUsage{}, ByModel: []store.ModelUsage{}, ByRole: []store.KeyUsage{},
	}
	coverage := store.ReleaseCoverage{
		Releases: completeCoverage(0), Attempts: completeCoverage(0), Milestones: completeCoverage(0),
		PullRequests: store.SourceCoverage{State: store.CoveragePartial, Reason: store.CoverageReasonIncomplete, CheckedAt: minutes(0)},
		Escalations:  completeCoverage(0),
	}
	counts := store.ReleaseCounts{Versions: 1, Escalated: &escalated}
	snap.Releases = &store.ReleaseOutcomes{ObservedAt: t0, Coverage: coverage, Counts: counts, Versions: []store.ReleaseVersion{{
		Tag: "release/0.0.7", State: store.ReleaseStateEscalated, LatestAt: t0,
		Milestone:        &store.ReleaseMilestone{Number: 6, Title: "release/0.0.7", URL: "https://github.com/owner/repo/milestone/6"},
		PullRequests:     []store.ReleasePullRequest{{Number: 53, URL: "https://github.com/owner/repo/pull/53", MergedAt: t0}},
		EscalationReason: "Release notes check failed twice",
	}}}
	return Input{Repository: "owner/repo", Slots: 1, Snapshot: snap, HistoryLimit: DefaultHistoryLimit, Providers: []ProviderPause{{
		Provider: "antigravity", Groups: []string{"claude-gpt"}, Paused: true, Reason: "usage_limit", ObservedAt: t0, NextAttempt: next, Slots: []int{1}, Runs: []string{"run-7"},
	}}}
}

func TestStatusContractWithCollectedData(t *testing.T) {
	in := contractInput()
	s := NewServer(ServerOptions{Repository: in.Repository, Slots: in.Slots, Warn: func(err error) { t.Errorf("warn: %v", err) }})
	s.Publish(in.Snapshot)
	s.SetProviders(in.Providers)
	compareStatusContract(t, serve(t, s, StatusPath), "status-contract.json")
}

func TestStatusContractWithoutCollectedData(t *testing.T) {
	s := NewServer(ServerOptions{Warn: func(err error) { t.Errorf("warn: %v", err) }})
	compareStatusContract(t, serve(t, s, StatusPath), "status-contract-empty.json")
	s.Publish(&store.Snapshot{GeneratedAt: t0})
	compareStatusContract(t, serve(t, s, StatusPath), "status-contract-empty.json")
}

func TestStatusSurvivesAnInvalidLimitPercent(t *testing.T) {
	in := contractInput()
	invalid := math.NaN()
	in.Snapshot.ProviderLimits[0].Windows[0].UsedPercent = &invalid
	s := NewServer(ServerOptions{Warn: func(err error) { t.Errorf("warn: %v", err) }})
	s.Publish(in.Snapshot)
	st := statusBody(t, serve(t, s, StatusPath))
	if len(st.ProviderLimits) != 1 || st.ProviderLimits[0].Windows[0].UsedPercent != nil {
		t.Errorf("limits = %+v, want an unknown percent", st.ProviderLimits)
	}
}

func TestStatusCopiesLimitsAndPausedGroups(t *testing.T) {
	in := contractInput()
	copied := copyProviders(in.Providers)
	st := newStatus(in, "id", 1)
	in.Providers[0].Groups[0] = "changed"
	in.Snapshot.Availability[0].Groups[0] = "changed"
	*in.Snapshot.ProviderLimits[0].Windows[0].UsedPercent = 99
	if !reflect.DeepEqual(copied[0].Groups, []string{"claude-gpt"}) {
		t.Errorf("copied pause groups = %v", copied[0].Groups)
	}
	if !reflect.DeepEqual(st.Providers[0].Groups, []string{"claude-gpt"}) || !reflect.DeepEqual(st.Providers[1].Groups, []string{"gpt"}) {
		t.Errorf("status groups = %+v", st.Providers)
	}
	if got := *st.ProviderLimits[0].Windows[0].UsedPercent; got != 12 {
		t.Errorf("status percent = %v, want the published value", got)
	}
}

func TestStatusKeepsUnknownAndEmptyPullRequestsApart(t *testing.T) {
	record := func(id int64, tag string) store.ReleaseRecord {
		return store.ReleaseRecord{ID: id, Tag: tag, CreatedAt: t0, PublishedAt: minutes(1)}
	}
	unavailable := store.SourceCoverage{State: store.CoverageUnavailable, Reason: store.CoverageReasonForbidden, CheckedAt: minutes(0)}
	out := store.ReconcileReleases(store.ReleaseObservation{
		ObservedAt: t0,
		Releases:   []store.ReleaseRecord{record(1, "release/0.0.1"), record(2, "release/0.0.2"), record(3, "release/0.0.3")},
		Milestones: []store.MilestoneRecord{
			{Number: 1, Title: "release/0.0.1", State: "closed", PullRequests: []store.ReleasePullRequest{}},
			{Number: 2, Title: "release/0.0.2", State: "closed"},
		},
		Coverage: store.ReleaseCoverage{Releases: completeCoverage(0), Attempts: completeCoverage(0), Milestones: unavailable, PullRequests: unavailable},
	})
	s := NewServer(ServerOptions{Warn: func(err error) { t.Errorf("warn: %v", err) }})
	s.Publish(&store.Snapshot{GeneratedAt: t0, Releases: &out})
	var body struct {
		Releases struct {
			State    string `json:"state"`
			Versions []struct {
				Tag          string          `json:"tag"`
				Milestone    json.RawMessage `json:"milestone"`
				PullRequests json.RawMessage `json:"pull_requests"`
			} `json:"versions"`
		} `json:"releases"`
	}
	if err := json.Unmarshal(serve(t, s, StatusPath), &body); err != nil {
		t.Fatal(err)
	}
	if body.Releases.State != ReleaseDataCurrent {
		t.Errorf("release state = %q, want it independent of milestone coverage", body.Releases.State)
	}
	want := map[string][2]string{
		"release/0.0.1": {`{"number":1,"title":"release/0.0.1","url":""}`, "[]"},
		"release/0.0.2": {`{"number":2,"title":"release/0.0.2","url":""}`, "null"},
		"release/0.0.3": {"null", "null"},
	}
	if len(body.Releases.Versions) != len(want) {
		t.Fatalf("versions = %+v", body.Releases.Versions)
	}
	for _, v := range body.Releases.Versions {
		if got := [2]string{string(v.Milestone), string(v.PullRequests)}; got != want[v.Tag] {
			t.Errorf("%s = %q, want %q", v.Tag, got, want[v.Tag])
		}
	}
}
