package store

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var contentionNow = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

func runningState(heartbeat time.Time) FactoryState {
	started := heartbeat.Add(-90 * time.Minute)
	stageSince := heartbeat.Add(-2 * time.Minute)
	return FactoryState{
		SchemaVersion: StateSchemaVersion,
		Repository:    "owner/repo",
		PID:           4242,
		StartedAt:     started,
		HeartbeatAt:   heartbeat,
		Status:        ProcessRunning,
		Slots:         3,
		BusySlots:     2,
		SlotActivity: []SlotState{
			{Slot: 1, Busy: true, RunID: "r1", Kind: KindIssue, IssueNumber: 42, Provider: "claude", Stage: StageCoding, StartedAt: &started, StageSince: &stageSince},
			{Slot: 2, Busy: true, RunID: "r2", Kind: KindArchive, ArchiveChange: "my-change", Provider: "codex", Stage: StageArchiving, StartedAt: &stageSince},
			{Slot: 3},
		},
		DashboardAddr: "http://127.0.0.1:8080",
	}
}

func writeTestState(t *testing.T, root string, st FactoryState) {
	t.Helper()
	s, err := Open(root, "Owner", "Repo")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteState(st); err != nil {
		t.Fatal(err)
	}
}

func report(t *testing.T, rep ContentionReport) string {
	t.Helper()
	var buf bytes.Buffer
	if err := WriteContentionReport(&buf, rep); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestObserveContentionHeartbeatBoundary(t *testing.T) {
	cases := []struct {
		name string
		age  time.Duration
		want ContentionStatus
	}{
		{"zero", 0, ContentionRecent},
		{"exactly 30s", RecentHeartbeat, ContentionRecent},
		{"just over 30s", RecentHeartbeat + time.Nanosecond, ContentionStale},
		{"minutes", 5 * time.Minute, ContentionStale},
		{"future", -time.Second, ContentionUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeTestState(t, root, runningState(contentionNow.Add(-tc.age)))
			rep := ObserveContention(root, "OWNER", "repo", contentionNow)
			if rep.Status != tc.want {
				t.Fatalf("status = %v (%s), want %v", rep.Status, rep.Reason, tc.want)
			}
			out := report(t, rep)
			if !strings.Contains(out, "owner/repo is already owned") {
				t.Errorf("report misses repository:\n%s", out)
			}
			switch tc.want {
			case ContentionRecent:
				if strings.Contains(out, "stale") {
					t.Errorf("recent snapshot reported stale:\n%s", out)
				}
			case ContentionStale:
				if !strings.Contains(out, "may be stale") || !strings.Contains(out, "keeps running") {
					t.Errorf("stale snapshot not warned:\n%s", out)
				}
			case ContentionUnavailable:
				if !strings.Contains(out, "Status unavailable: status snapshot is dated in the future.") || strings.Contains(out, "4242") {
					t.Errorf("future snapshot shown:\n%s", out)
				}
			}
		})
	}
}

func TestWriteContentionReportRecent(t *testing.T) {
	root := t.TempDir()
	writeTestState(t, root, runningState(contentionNow.Add(-5*time.Second)))
	out := report(t, ObserveContention(root, "owner", "repo", contentionNow))
	for _, want := range []string{
		"Last observation 5s ago: pid 4242, uptime 1h30m0s, slots 2/3 busy\n",
		"  slot 1: issue #42 provider claude stage coding for 2m0s\n",
		"  slot 2: archive my-change provider codex stage archiving for 2m0s\n",
		"  slot 3: idle\n",
		"Dashboard: http://127.0.0.1:8080\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report misses %q:\n%s", want, out)
		}
	}
}

func TestWriteContentionReportDrainingOwner(t *testing.T) {
	root := t.TempDir()
	st := runningState(contentionNow.Add(-5 * time.Second))
	since := contentionNow.Add(-12 * time.Minute)
	st.Status, st.DrainingSince = ProcessDraining, &since
	writeTestState(t, root, st)
	rep := ObserveContention(root, "owner", "repo", contentionNow)
	if rep.Status != ContentionRecent || rep.State.Status != ProcessDraining {
		t.Fatalf("draining owner = %v %q", rep.Status, rep.Reason)
	}
	out := report(t, rep)
	for _, want := range []string{
		"owner/repo is already owned by another local dumb-factory process; exiting.\n",
		"Last observation 5s ago: pid 4242, uptime 1h30m0s, slots 2/3 busy\n",
		"The owner is stopping since 2026-12-18T11:48:00Z (11m55s before the last observation): it drains its running work and exits when that work finishes.\n",
		"  slot 1: issue #42 provider claude stage coding for 2m0s\n",
		"  slot 2: archive my-change provider codex stage archiving for 2m0s\n",
		"Dashboard: http://127.0.0.1:8080\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report misses %q:\n%s", want, out)
		}
	}

	st.DrainingSince = nil
	writeTestState(t, root, st)
	if out := report(t, ObserveContention(root, "owner", "repo", contentionNow)); !strings.Contains(out, "The owner is stopping: it drains its running work") {
		t.Errorf("draining owner without a start time:\n%s", out)
	}
	if out := report(t, ObserveContention(root, "owner", "repo", contentionNow.Add(time.Minute))); !strings.Contains(out, "may be stale") || !strings.Contains(out, "The owner is stopping") {
		t.Errorf("stale draining owner:\n%s", out)
	}
}

func TestObserveContentionUnusableSnapshots(t *testing.T) {
	write := func(t *testing.T, root string, data string) {
		t.Helper()
		s, err := Open(root, "owner", "repo")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(s.StatePath(), []byte(data), FilePerm); err != nil {
			t.Fatal(err)
		}
	}
	recent := contentionNow.Add(-time.Second)
	cases := []struct {
		name   string
		setup  func(t *testing.T, root string)
		reason string
	}{
		{"absent", func(*testing.T, string) {}, "no status snapshot"},
		{"malformed", func(t *testing.T, root string) { write(t, root, `{"schema_version":1,`) }, "unreadable or malformed"},
		{"newer schema", func(t *testing.T, root string) {
			write(t, root, `{"schema_version":99,"repository":"owner/repo","status":"running","pid":7}`)
		}, "unreadable or malformed"},
		{"oversized", func(t *testing.T, root string) {
			write(t, root, `{"schema_version":1,"x":"`+strings.Repeat("a", MaxSharedFileSize)+`"}`)
		}, "unreadable or malformed"},
		{"unreadable", func(t *testing.T, root string) {
			s, err := Open(root, "owner", "repo")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(s.StatePath(), DirPerm); err != nil {
				t.Fatal(err)
			}
		}, "unreadable or malformed"},
		{"stopped", func(t *testing.T, root string) {
			st := runningState(recent)
			st.Status = ProcessStopped
			writeTestState(t, root, st)
		}, "not from a running factory"},
		{"other repository", func(t *testing.T, root string) {
			st := runningState(recent)
			st.Repository = "owner/other"
			writeTestState(t, root, st)
		}, "another repository"},
		{"no heartbeat", func(t *testing.T, root string) {
			st := runningState(recent)
			st.HeartbeatAt = time.Time{}
			writeTestState(t, root, st)
		}, "no heartbeat"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			tc.setup(t, root)
			rep := ObserveContention(root, "owner", "repo", contentionNow)
			if rep.Status != ContentionUnavailable || !strings.Contains(rep.Reason, tc.reason) {
				t.Fatalf("report = %v %q, want unavailable %q", rep.Status, rep.Reason, tc.reason)
			}
			out := report(t, rep)
			if !strings.Contains(out, "owner/repo is already owned") || !strings.Contains(out, "Status unavailable") {
				t.Errorf("unavailable report:\n%s", out)
			}
			for _, leaked := range []string{"4242", "pid", "slot", "Dashboard", "owner/other"} {
				if strings.Contains(out, leaked) {
					t.Errorf("unavailable report shows snapshot detail %q:\n%s", leaked, out)
				}
			}
		})
	}
}

func TestObserveContentionIsReadOnly(t *testing.T) {
	root := t.TempDir()
	if rep := ObserveContention(root, "owner", "repo", contentionNow); rep.Status != ContentionUnavailable {
		t.Fatalf("status = %v", rep.Status)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("observation created files: %v %v", entries, err)
	}

	writeTestState(t, root, runningState(contentionNow))
	path := filepath.Join(root, AppDirName, "owner", "repo", StateFileName)
	old := contentionNow.Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = report(t, ObserveContention(root, "owner", "repo", contentionNow))
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) || !info.ModTime().Equal(old) {
		t.Error("observation modified state.json")
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "runs,state.json" {
		t.Errorf("repository directory = %v", names)
	}
}

func TestWriteContentionReportSanitizesTerminalOutput(t *testing.T) {
	root := t.TempDir()
	st := runningState(contentionNow)
	st.SlotActivity[0].Provider = "cla\x1b]0;pwned\x07ude\r\n"
	st.SlotActivity[0].Stage = Stage("cod\x1b[2Jing\u202e")
	st.SlotActivity[1].ArchiveChange = "ch\x00ange\t" + strings.Repeat("x", 500)
	st.Waiting = []WaitingPR{{IssueNumber: 10, PRURL: "https://github.com/o/r/pull/42\r\n"}}
	st.DashboardAddr = "http://127.0.0.1:1\x1b[31m"
	writeTestState(t, root, st)
	s, err := Open(root, "owner", "repo")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(s.StatePath())
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data, []byte(`"schema_version"`), []byte(`"prompt": "SECRET PROMPT", "schema_version"`), 1)
	if err := os.WriteFile(s.StatePath(), data, FilePerm); err != nil {
		t.Fatal(err)
	}

	rep := ObserveContention(root, "owner", "repo", contentionNow)
	if rep.Status != ContentionRecent {
		t.Fatalf("status = %v (%s)", rep.Status, rep.Reason)
	}
	out := report(t, rep)
	for _, r := range out {
		if r != '\n' && (r < 0x20 || r == 0x7f || r == '\u202e') {
			t.Fatalf("report contains control character %U:\n%q", r, out)
		}
	}
	if strings.Contains(out, "SECRET PROMPT") {
		t.Errorf("report shows unknown fields:\n%s", out)
	}
	for _, want := range []string{"provider cla]0;pwnedude stage cod[2Jing", "waiting PR for issue #10: https://github.com/o/r/pull/42\n", "Dashboard: http://127.0.0.1:1[31m"} {
		if !strings.Contains(out, want) {
			t.Errorf("report misses %q:\n%q", want, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if len(line) > 2*maxReportedText {
			t.Errorf("unbounded line (%d bytes): %q", len(line), line)
		}
	}
}

func TestWriteContentionReportBoundsSlots(t *testing.T) {
	st := runningState(contentionNow)
	st.SlotActivity = nil
	for i := 1; i <= maxReportedSlots+5; i++ {
		st.SlotActivity = append(st.SlotActivity, SlotState{Slot: i})
	}
	out := report(t, ContentionReport{Repository: "owner/repo", Status: ContentionRecent, State: st})
	if got := strings.Count(out, ": idle\n"); got != maxReportedSlots {
		t.Errorf("printed %d slots, want %d", got, maxReportedSlots)
	}
	if !strings.Contains(out, "... 5 more slots") {
		t.Errorf("missing truncation note:\n%s", out)
	}
}

func TestReadSharedFileUpToItsLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), ReportFileName)
	if err := os.WriteFile(path, []byte("12345"), FilePerm); err != nil {
		t.Fatal(err)
	}
	if data, err := ReadSharedFileUpTo(path, 5); err != nil || string(data) != "12345" {
		t.Errorf("read = %q, %v", data, err)
	}
	if data, err := ReadSharedFileUpTo(path, 4); err == nil {
		t.Errorf("a file above the limit reads as %q", data)
	}
}
