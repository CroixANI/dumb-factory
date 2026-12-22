package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

const ProviderEventsFileName = "provider-events.jsonl"

const MaxProviderEventLineBytes = 16 << 10

const DefaultProviderHistoryLimit = 100

type ProviderEvent struct {
	Time        time.Time  `json:"ts"`
	Kind        string     `json:"kind"`
	Provider    string     `json:"provider"`
	Role        string     `json:"role,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	NextAttempt *time.Time `json:"next_attempt,omitempty"`
	ResetAt     *time.Time `json:"reset_at,omitempty"`
	Slots       []int      `json:"slots,omitempty"`
}

func cloneProviderEvent(e ProviderEvent) ProviderEvent {
	e.Time = e.Time.UTC()
	e.NextAttempt = utcPtr(e.NextAttempt)
	e.ResetAt = utcPtr(e.ResetAt)
	if e.Slots != nil {
		e.Slots = append([]int(nil), e.Slots...)
	}
	return e
}

func (s *Store) AppendProviderEvent(e ProviderEvent) error {
	e = cloneProviderEvent(e)
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode provider event: %w", err)
	}
	if len(line)+1 > MaxProviderEventLineBytes {
		return fmt.Errorf("provider event exceeds %d bytes", MaxProviderEventLineBytes)
	}
	f, err := os.OpenFile(filepath.Join(s.dir, ProviderEventsFileName), os.O_RDWR|os.O_CREATE|os.O_APPEND, FilePerm)
	if err != nil {
		return fmt.Errorf("open provider events: %w", err)
	}
	torn, err := endsWithoutNewline(f)
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("inspect provider events: %w", err)
	}
	buf := make([]byte, 0, len(line)+2)
	if torn {
		buf = append(buf, '\n')
	}
	buf = append(buf, line...)
	buf = append(buf, '\n')
	if _, err := f.Write(buf); err != nil {
		_ = f.Close()
		return fmt.Errorf("append provider event: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close provider events: %w", err)
	}
	return nil
}

func (s *Store) ReadProviderEvents(limit int) (events []ProviderEvent, skipped int, err error) {
	f, err := os.Open(filepath.Join(s.dir, ProviderEventsFileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("open provider events: %w", err)
	}
	defer func() { _ = f.Close() }()
	br := bufio.NewReaderSize(f, 16<<10)
	var line []byte
	oversized := false
	for {
		chunk, rerr := br.ReadSlice('\n')
		if !oversized {
			if len(line)+len(chunk) > MaxProviderEventLineBytes {
				oversized = true
				line = line[:0]
			} else {
				line = append(line, chunk...)
			}
		}
		switch {
		case rerr == nil:
			if oversized {
				skipped++
			} else if ev, ok := decodeProviderEvent(line); ok {
				events = append(events, ev)
			} else if len(bytes.TrimSpace(line)) > 0 {
				skipped++
			}
			line = line[:0]
			oversized = false
		case errors.Is(rerr, bufio.ErrBufferFull):
			continue
		case errors.Is(rerr, io.EOF):
			if oversized || len(line) > 0 {
				skipped++
			}
			return tailProviderEvents(events, limit), skipped, nil
		default:
			return tailProviderEvents(events, limit), skipped, fmt.Errorf("read provider events: %w", rerr)
		}
	}
}

func decodeProviderEvent(line []byte) (ProviderEvent, bool) {
	var e ProviderEvent
	if err := json.Unmarshal(bytes.TrimSpace(line), &e); err != nil || e.Kind == "" || e.Provider == "" || e.Time.IsZero() {
		return ProviderEvent{}, false
	}
	return cloneProviderEvent(e), true
}

func tailProviderEvents(events []ProviderEvent, limit int) []ProviderEvent {
	if limit > 0 && len(events) > limit {
		events = events[len(events)-limit:]
	}
	return events
}
