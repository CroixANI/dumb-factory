package store

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestStateRecordsToolVersions(t *testing.T) {
	s, _ := openTest(t)
	clock := &fakeClock{now: t0}
	rec, err := s.Recover(clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	versions := []ToolVersion{{Name: "git", Version: "git version 2.56.1"}, {Name: "claude", Version: "unknown"}}
	w, err := NewWriter(s, rec, WriterOptions{Now: clock.Now, Repository: "o/r", Slots: 1, ToolVersions: versions})
	if err != nil {
		t.Fatal(err)
	}
	versions[0].Version = "changed"
	closeWriter(t, w)

	st, err := s.ReadState()
	if err != nil {
		t.Fatal(err)
	}
	want := []ToolVersion{{Name: "git", Version: "git version 2.56.1"}, {Name: "claude", Version: "unknown"}}
	if !reflect.DeepEqual(st.ToolVersions, want) {
		t.Fatalf("tool_versions = %+v, want %+v", st.ToolVersions, want)
	}
	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var reader struct {
		SchemaVersion int           `json:"schema_version"`
		Status        ProcessStatus `json:"status"`
	}
	if err := json.Unmarshal(data, &reader); err != nil || reader.SchemaVersion != StateSchemaVersion || reader.Status != ProcessStopped {
		t.Errorf("old reader got %+v, %v from %s", reader, err, data)
	}
}

func TestStateWithoutToolVersionsStaysReadable(t *testing.T) {
	old, err := DecodeState([]byte(`{"schema_version":1,"repository":"o/r","status":"running","slots":1}`))
	if err != nil || old.ToolVersions != nil {
		t.Fatalf("old state = %+v, %v", old, err)
	}
	data, err := json.Marshal(buildState(FactoryState{Slots: 1}, &Snapshot{}, nil))
	if err != nil || strings.Contains(string(data), "tool_versions") {
		t.Errorf("state without versions = %s, %v; want no tool_versions", data, err)
	}
}
