package store

import (
	"context"
	"io"
	"path/filepath"
	"testing"
	"time"
)

func TestSharedFilesReplaceWhileReaderIsOpen(t *testing.T) {
	s, _ := openTest(t)
	limitsAt := func(at time.Time) []ProviderLimits {
		l := usedLimits("claude", usedWindow(LimitWindow5h, 10))
		l.Provider, l.ObservedAt = "claude", at
		return []ProviderLimits{l}
	}
	observedAt := func(limits []ProviderLimits, err error) (time.Time, error) {
		if err != nil || len(limits) != 1 {
			return time.Time{}, err
		}
		return limits[0].ObservedAt, nil
	}
	heartbeat := func(st FactoryState, err error) (time.Time, error) { return st.HeartbeatAt, err }
	reportPath := filepath.Join(s.dir, ReportFileName)
	tests := []struct {
		name   string
		path   string
		write  func(time.Time) error
		decode func([]byte) (time.Time, error)
	}{
		{
			name: StateFileName,
			path: s.StatePath(),
			write: func(at time.Time) error {
				return s.WriteState(FactoryState{SchemaVersion: StateSchemaVersion, Repository: "o/r", HeartbeatAt: at})
			},
			decode: func(raw []byte) (time.Time, error) { return heartbeat(DecodeState(raw)) },
		},
		{
			name:   LimitsFileName,
			path:   s.LimitsPath(),
			write:  func(at time.Time) error { return s.WriteLimits(limitsAt(at)) },
			decode: func(raw []byte) (time.Time, error) { return observedAt(DecodeLimits(raw)) },
		},
		{
			name:   ReportFileName,
			path:   reportPath,
			write:  func(at time.Time) error { return WriteSharedFileAtomic(reportPath, []byte(at.Format(time.RFC3339))) },
			decode: func(raw []byte) (time.Time, error) { return time.Parse(time.RFC3339, string(raw)) },
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			first, second := t0, t0.Add(time.Minute)
			if err := test.write(first); err != nil {
				t.Fatal(err)
			}
			reader, err := openResumeFile(test.path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = reader.Close() }()

			if err := test.write(second); err != nil {
				t.Fatalf("replace while a reader is open: %v", err)
			}
			current, err := ReadSharedFile(test.path)
			if err != nil {
				t.Fatal(err)
			}
			if at, err := test.decode(current); err != nil || !at.Equal(second) {
				t.Fatalf("new reader sees %v, %v, want %v", at, err, second)
			}
			raw, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			if at, err := test.decode(raw); err != nil || !at.Equal(first) {
				t.Fatalf("open reader sees %v, %v, want %v", at, err, first)
			}
		})
	}
}

func TestHeartbeatIsWrittenWhileStateReaderIsOpen(t *testing.T) {
	s, _ := openTest(t)
	w, clock, ticker := startSlotClock(t, s, t0, 1, true)
	reader, err := openResumeFile(s.StatePath())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()

	at := clock.Advance(time.Minute)
	slotHeartbeat(t, w, ticker, at)
	if health := w.Snapshot().Health; health.StorageErrors != 0 || health.LastError != "" {
		t.Fatalf("heartbeat with an open reader reported %+v", health)
	}
}

func TestMailboxOwnersReplaceWhileReaderIsOpen(t *testing.T) {
	readOpen := func(t *testing.T, reader io.Reader, value any, fields string) {
		t.Helper()
		raw, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		if err := decodeResumeJSON(raw, value, fields); err != nil {
			t.Fatalf("open reader sees %q: %v", raw, err)
		}
	}
	t.Run(controlMailboxDir, func(t *testing.T) {
		c := newControlTest(t)
		_, m := c.start(t, "repo", "sonnet")
		reader, err := openResumeFile(filepath.Join(m.dir.path, resumeOwnerFile))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = reader.Close() }()

		ticket := c.submit(t, "repo", "coder")
		agents := controlTestAgents("opus")
		if handled := c.poll(t, m, ControlResult{Outcome: ControlApplied, Agents: &agents}); len(handled) != 1 {
			t.Fatalf("handled = %+v", handled)
		}
		if got, err := ticket.Wait(context.Background()); err != nil || got.Outcome != ControlApplied {
			t.Fatalf("wait = %+v, %v", got, err)
		}
		if m.unpublished {
			t.Fatal("switch left the advertised settings unpublished")
		}
		if live := c.list(t, "owner/repo"); live[0].ControlAgents != agents {
			t.Fatalf("new reader sees %+v, want %+v", live[0].ControlAgents, agents)
		}
		var old controlOwner
		readOpen(t, reader, &old, controlOwnerFields)
		if old.Generation != m.owner.Generation || old.Coder.Model != "sonnet" {
			t.Fatalf("open reader sees %+v, want the settings before the switch", old)
		}
	})
	t.Run(resumeMailboxDir, func(t *testing.T) {
		lock, err := AcquireRepoLock(t.TempDir(), "Owner", "Repo")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := lock.Release(); err != nil {
				t.Error(err)
			}
		})
		dir, err := openResumeDir(filepath.Dir(lock.path), true)
		if err != nil {
			t.Fatal(err)
		}
		generation, err := newResumeToken()
		if err != nil {
			t.Fatal(err)
		}
		stale := resumeOwner{resumeVersion, lock.repo, generation}
		if err := dir.write(context.Background(), resumeOwnerFile, stale, true); err != nil {
			t.Fatal(err)
		}
		reader, err := openResumeFile(filepath.Join(dir.path, resumeOwnerFile))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = reader.Close() }()

		m, err := lock.StartResumeMailbox()
		if err != nil {
			t.Fatalf("start with a stale owner marker open: %v", err)
		}
		var current resumeOwner
		if err := dir.read(resumeOwnerFile, &current, resumeOwnerFields); err != nil || current != m.owner || current == stale {
			t.Fatalf("new reader sees %+v, %v, want %+v", current, err, m.owner)
		}
		var old resumeOwner
		readOpen(t, reader, &old, resumeOwnerFields)
		if old != stale {
			t.Fatalf("open reader sees %+v, want %+v", old, stale)
		}
	})
}
