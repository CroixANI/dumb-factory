package store

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func goldenFields(t *testing.T, name string) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "contract", name))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func snapshotFields(t *testing.T, snap *Snapshot) map[string]json.RawMessage {
	t.Helper()
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var fields, aggregates, releases map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(fields["aggregates"], &aggregates); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(fields["releases"], &releases); err != nil {
		t.Fatal(err)
	}
	return map[string]json.RawMessage{
		"provider_limits": fields["provider_limits"],
		"availability":    fields["availability"],
		"counts":          releases["counts"],
		"versions":        releases["versions"],
		"last_7_days":     aggregates["last_7_days"],
	}
}

func compareFields(t *testing.T, got, want map[string]json.RawMessage) {
	t.Helper()
	for name, raw := range want {
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			t.Fatal(err)
		}
		if string(got[name]) != compact.String() {
			t.Errorf("%s =\n%s\nwant\n%s", name, got[name], compact.String())
		}
	}
	if len(got) != len(want) {
		t.Errorf("compared %d fields, want %d", len(got), len(want))
	}
}

func contractSnapshot() *Snapshot {
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, time.UTC) }
	link := "https://github.com/owner/repo/"
	var usage Usage
	usage.add(&Step{
		Provider: "claude", Model: "opus", Role: "review", DurationMS: 295000,
		InputTokens: ptr(int64(1290000)), OutputTokens: ptr(int64(94000)), ReasoningTokens: ptr(int64(0)), CostUSD: ptr(2.56),
	})
	return &Snapshot{
		ProviderLimits: []ProviderLimits{
			{Provider: "antigravity", Group: "claude-gpt", Label: "Claude/GPT", Source: "agy_usage", ObservedAt: at(26, 12, 50), Windows: []LimitWindow{
				{Kind: LimitWindow5h, UsedPercent: percentOf(100), DurationSeconds: LimitWindow5hSeconds, ResetsAt: ptr(at(26, 13, 4))},
				{Kind: LimitWindowWeekly, DurationSeconds: LimitWindowWeeklySeconds},
			}},
			{Provider: "claude", ObservedAt: at(26, 12, 50), Windows: []LimitWindow{
				{Kind: LimitWindow5h, UsedPercent: percentOf(0), DurationSeconds: LimitWindow5hSeconds, ResetsAt: ptr(at(26, 15, 20))},
			}},
		},
		Availability: []ProviderAvailability{{
			Provider: "antigravity", Groups: []string{"claude-gpt"}, Status: ProviderPaused, Reason: "usage_limit", ReasonCode: PauseReasonQuota,
			Slots: []int{3}, Cycles: []string{"cycle-145"},
		}},
		Releases: &ReleaseOutcomes{
			Counts: ReleaseCounts{Versions: 2, Published: 1, Escalated: ptr(1)},
			Versions: []ReleaseVersion{
				{
					Tag: "release/0.0.7", State: ReleaseStatePublished, Attempts: []PublicationAttempt{}, LatestAt: at(26, 11, 2),
					Milestone:    &ReleaseMilestone{Number: 6, Title: "release/0.0.7", URL: link + "milestone/6"},
					PullRequests: []ReleasePullRequest{{Number: 53, URL: link + "pull/53", MergedAt: at(26, 10, 24)}},
				},
				{
					Tag: "release/0.0.6", State: ReleaseStateEscalated, Attempts: []PublicationAttempt{}, LatestAt: at(24, 17, 40),
					Milestone:    &ReleaseMilestone{Number: 5, Title: "release/0.0.6", URL: link + "milestone/5"},
					PullRequests: []ReleasePullRequest{}, EscalationReason: "Release notes check failed twice",
				},
			},
		},
		Aggregates: Aggregates{Last7Days: &UsageWindow{
			From: "2026-12-20", To: "2026-12-26",
			ByProvider: []KeyUsage{{Key: "claude", Usage: usage}},
			ByModel:    []ModelUsage{{Provider: "claude", Model: "opus", Usage: usage}},
			ByRole:     []KeyUsage{{Key: "review", Usage: usage}},
		}},
	}
}

func TestSnapshotContractWithCollectedData(t *testing.T) {
	compareFields(t, snapshotFields(t, contractSnapshot()), goldenFields(t, "snapshot.json"))
}

func TestWriterReportsUncollectedDataWithoutZeros(t *testing.T) {
	observed := completeObservation(10, []ReleaseRecord{testRelease(1, "release/0.0.2", 8)}, nil)
	w, _ := newFakeWriter(t, newFakeBackend(), WriterOptions{Repository: "croixani/dumb-factory", Providers: []string{"claude"}, Releases: &observed})
	compareFields(t, snapshotFields(t, w.Snapshot()), goldenFields(t, "snapshot-empty.json"))
}

func TestPausedGroupsAreCopied(t *testing.T) {
	in := []ProviderAvailability{{Provider: "antigravity", Groups: []string{"claude-gpt"}}, {Provider: "claude"}}
	out := cloneState(FactoryState{Providers: in}).Providers
	in[0].Groups[0] = "changed"
	if !reflect.DeepEqual(out[0].Groups, []string{"claude-gpt"}) || out[1].Groups != nil {
		t.Errorf("cloned groups = %v and %v", out[0].Groups, out[1].Groups)
	}
}

func TestStateFileKeepsOptionalPausedGroups(t *testing.T) {
	s, _ := openTest(t)
	old := `{"schema_version":1,"providers":[{"provider":"claude","status":"paused","slots":[1],"cycles":[]}]}`
	if err := os.WriteFile(s.StatePath(), []byte(old), FilePerm); err != nil {
		t.Fatal(err)
	}
	st, err := s.ReadState()
	if err != nil || len(st.Providers) != 1 || st.Providers[0].Groups != nil {
		t.Fatalf("state without groups = %+v, %v", st.Providers, err)
	}
	if err := s.WriteState(st); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(s.StatePath()); err != nil || strings.Contains(string(data), "groups") {
		t.Errorf("a pause without groups wrote %s, %v", data, err)
	}
	st.Providers[0].Groups = []string{"gemini"}
	if err := s.WriteState(st); err != nil {
		t.Fatal(err)
	}
	if st, err = s.ReadState(); err != nil || !reflect.DeepEqual(st.Providers[0].Groups, []string{"gemini"}) {
		t.Errorf("restored groups = %+v, %v", st.Providers, err)
	}
}

func TestCollectedReleaseDetailsAreAMaterialChange(t *testing.T) {
	outcomes := func(prs []ReleasePullRequest, escalated *int) *ReleaseOutcomes {
		return &ReleaseOutcomes{Counts: ReleaseCounts{Escalated: escalated}, Versions: []ReleaseVersion{{Tag: "release/0.0.2", PullRequests: prs}}}
	}
	if !sameReleaseOutcomes(outcomes([]ReleasePullRequest{}, ptr(0)), outcomes([]ReleasePullRequest{}, ptr(0))) {
		t.Error("equal release details in separate memory differ")
	}
	if sameReleaseOutcomes(outcomes(nil, nil), outcomes([]ReleasePullRequest{}, nil)) {
		t.Error("collected but empty pull requests equal uncollected ones")
	}
	if sameReleaseOutcomes(outcomes(nil, nil), outcomes(nil, ptr(0))) {
		t.Error("a measured zero of escalated releases equals an uncollected count")
	}
}
