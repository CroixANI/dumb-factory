package store

import "testing"

func testAgents(model string, temporary bool) ControlAgents {
	return ControlAgents{Coder: ControlRole{Enabled: true, Provider: "claude", Binary: "claude", Transport: "headless", Model: model, Temporary: temporary}}
}

func TestWriterPublishesTheLatestAgents(t *testing.T) {
	startup := testAgents("opus", false)
	be := newFakeBackend()
	w, _ := newFakeWriter(t, be, WriterOptions{Agents: &startup, QueueSize: 2})
	first := w.Snapshot()
	if first.Agents == nil || *first.Agents != startup {
		t.Fatalf("startup agents = %+v, want %+v", first.Agents, startup)
	}

	gate := make(chan struct{})
	be.set(func(f *fakeBackend) { f.gate = gate })
	blockedFullQueue(t, w, 2)
	w.SetAgents(testAgents("haiku", true))
	latest := testAgents("sonnet", true)
	w.SetAgents(latest)
	releaseGate(be)
	waitFor(t, w, "the latest agents", func(s *Snapshot) bool { return *s.Agents == latest })
	if *first.Agents != startup {
		t.Errorf("an earlier snapshot changed to %+v", first.Agents)
	}

	w.SetAgents(startup)
	closeWriter(t, w)
	if got := w.Snapshot().Agents; *got != startup {
		t.Errorf("agents after the close = %+v, want the reset that preceded it", got)
	}
	w.SetAgents(latest)
	if got := w.Snapshot().Agents; *got != startup {
		t.Errorf("a closed writer accepted %+v", got)
	}
}

func TestWriterIgnoresUnchangedAgents(t *testing.T) {
	startup := testAgents("opus", false)
	w, _ := newFakeWriter(t, newFakeBackend(), WriterOptions{Agents: &startup})
	before := w.Snapshot()
	w.SetAgents(startup)
	after := waitFor(t, w, "the next snapshot", func(s *Snapshot) bool { return s.GeneratedAt.After(before.GeneratedAt) })
	if !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("unchanged agents moved the data time from %s to %s", before.UpdatedAt, after.UpdatedAt)
	}
}
