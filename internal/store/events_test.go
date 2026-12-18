package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadEventLogTornMalformedOversized(t *testing.T) {
	big := strings.Repeat("x", MaxEventLineBytes+10)
	input := strings.Join([]string{
		`{"ts":"2026-12-18T02:07:02Z","run_id":"r","type":"stage","stage":"coding"}`,
		``,
		`not json`,
		`{"ts":"2026-12-18T02:07:03Z","run_id":"r"}`,
		`{"type":"progress","note":"` + big + `"}`,
		`{"ts":"2026-12-18T02:07:04Z","run_id":"r","type":"progress","turn":3}`,
		`{"ts":"2026-12-18T02:07:05Z","type":"pro`,
	}, "\n")
	log, err := readEventLog(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(log.Events) != 2 || log.Events[0].Stage != StageCoding || log.Events[1].Turn != 3 {
		t.Errorf("events = %+v", log.Events)
	}
	if log.Malformed != 2 || log.Oversized != 1 || !log.TornTail {
		t.Errorf("log = malformed %d, oversized %d, torn %v", log.Malformed, log.Oversized, log.TornTail)
	}
}

func TestReadEventLogOversizedTail(t *testing.T) {
	log, err := readEventLog(strings.NewReader(strings.Repeat("y", MaxEventLineBytes+1)))
	if err != nil {
		t.Fatal(err)
	}
	if !log.TornTail || log.Oversized != 0 || len(log.Events) != 0 {
		t.Errorf("log = %+v", log)
	}
}

func TestReadEventsMissingFile(t *testing.T) {
	s, _ := openTest(t)
	r, err := s.StartRun(RunSummary{}, t0)
	if err != nil {
		t.Fatal(err)
	}
	log, err := s.ReadEvents(r.RunID)
	if err != nil || len(log.Events) != 0 {
		t.Errorf("ReadEvents on new run = %+v, %v", log, err)
	}
	if _, err := s.ReadEvents("../x"); err == nil {
		t.Error("ReadEvents accepted traversal")
	}
}

func TestAppendEventAfterTornLine(t *testing.T) {
	s, _ := openTest(t)
	r, err := s.StartRun(RunSummary{}, t0)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.runsDir, r.RunID, EventsFileName)
	if err := os.WriteFile(path, []byte(`{"ts":"2026-12-18T02:07:02Z","type":"st`), FilePerm); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendEvent(r.RunID, Event{Time: t0, Type: EventProgress, Note: "editing", Turn: 2}); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendEvent(r.RunID, Event{Time: t0, Type: EventStage, Stage: StagePublishingPR}); err != nil {
		t.Fatal(err)
	}
	log, err := s.ReadEvents(r.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(log.Events) != 2 || log.Malformed != 1 || log.TornTail {
		t.Fatalf("log = %+v", log)
	}
	if log.Events[0].Note != "editing" || log.Events[0].RunID != r.RunID || log.Events[1].Stage != StagePublishingPR {
		t.Errorf("events = %+v", log.Events)
	}
}

func TestAppendEventRejectsOversized(t *testing.T) {
	s, _ := openTest(t)
	r, err := s.StartRun(RunSummary{}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AppendEvent(r.RunID, Event{Time: t0, Type: EventProgress, Note: strings.Repeat("z", MaxEventLineBytes)}); err == nil {
		t.Error("oversized event appended")
	}
	if _, err := os.Stat(filepath.Join(s.runsDir, r.RunID, EventsFileName)); err == nil {
		data, _ := os.ReadFile(filepath.Join(s.runsDir, r.RunID, EventsFileName))
		if len(data) != 0 {
			t.Errorf("oversized event left data: %d bytes", len(data))
		}
	}
}
