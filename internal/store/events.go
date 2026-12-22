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
)

// MaxEventLineBytes bounds a single events.jsonl line. Longer lines are
// skipped when reading, and AppendEvent refuses to write them.
const MaxEventLineBytes = 1 << 20

// EventLog is the result of reading a run's events.jsonl.
type EventLog struct {
	// Events are the complete, decodable events in file order.
	Events []Event
	// Malformed counts complete lines that were not valid events.
	Malformed int
	// Oversized counts lines longer than MaxEventLineBytes.
	Oversized int
	// TornTail reports an incomplete final line (no trailing newline), as
	// left by a crash during an append. It is ignored.
	TornTail bool
}

// AppendEvent appends e as one complete JSON line to the run's events.jsonl.
// e.Time is stored in UTC and e.RunID is set to runID. If the previous
// append was torn, the incomplete line is terminated first so the new event
// stays readable.
func (s *Store) AppendEvent(runID string, e Event) error {
	dir, err := s.RunDir(runID)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("run %s: %w", runID, err)
	}
	e.RunID = runID
	e.Time = e.Time.UTC()
	if e.Step != nil {
		st := *e.Step
		st.StartedAt = utcPtr(st.StartedAt)
		st.FinishedAt = utcPtr(st.FinishedAt)
		e.Step = &st
	}
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode event for run %s: %w", runID, err)
	}
	if len(line) >= MaxEventLineBytes {
		return fmt.Errorf("event for run %s exceeds %d bytes", runID, MaxEventLineBytes)
	}

	path := filepath.Join(dir, EventsFileName)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, FilePerm)
	if err != nil {
		return fmt.Errorf("open events for run %s: %w", runID, err)
	}
	torn, err := endsWithoutNewline(f)
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("inspect events for run %s: %w", runID, err)
	}
	if _, err := f.Write(eventLine(line, torn)); err != nil {
		_ = f.Close()
		return fmt.Errorf("append event for run %s: %w", runID, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close events for run %s: %w", runID, err)
	}
	return nil
}

// eventLine frames a bounded JSON payload for one append. The optional
// leading newline terminates the previous record and belongs to its size.
func eventLine(line []byte, torn bool) []byte {
	line = append(line, '\n')
	if torn {
		return append([]byte{'\n'}, line...)
	}
	return line
}

// endsWithoutNewline reports whether a non-empty file lacks a final newline.
func endsWithoutNewline(f *os.File) (bool, error) {
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	if info.Size() == 0 {
		return false, nil
	}
	last := make([]byte, 1)
	if _, err := f.ReadAt(last, info.Size()-1); err != nil {
		return false, err
	}
	return last[0] != '\n', nil
}

// ReadEvents reads the run's events.jsonl with bounded memory per line. A
// missing file yields an empty log. Malformed, oversized and torn lines are
// counted and skipped.
func (s *Store) ReadEvents(runID string) (EventLog, error) {
	dir, err := s.RunDir(runID)
	if err != nil {
		return EventLog{}, err
	}
	f, err := os.Open(filepath.Join(dir, EventsFileName))
	if errors.Is(err, os.ErrNotExist) {
		return EventLog{}, nil
	}
	if err != nil {
		return EventLog{}, fmt.Errorf("open events for run %s: %w", runID, err)
	}
	defer func() { _ = f.Close() }()
	log, err := readEventLog(f)
	if err != nil {
		return log, fmt.Errorf("read events for run %s: %w", runID, err)
	}
	return log, nil
}

// readEventLog decodes newline-terminated events from r.
func readEventLog(r io.Reader) (EventLog, error) {
	var log EventLog
	br := bufio.NewReaderSize(r, 64<<10)
	var line []byte
	oversized := false
	for {
		chunk, err := br.ReadSlice('\n')
		if !oversized {
			if len(line)+len(chunk) > MaxEventLineBytes {
				oversized = true
				line = line[:0]
			} else {
				line = append(line, chunk...)
			}
		}
		switch {
		case err == nil:
			if oversized {
				log.Oversized++
			} else {
				decodeEventLine(&log, line)
			}
			line = line[:0]
			oversized = false
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			if oversized || len(line) > 0 {
				log.TornTail = true
			}
			return log, nil
		default:
			return log, err
		}
	}
}

// decodeEventLine decodes one complete line (including its newline).
func decodeEventLine(log *EventLog, line []byte) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return
	}
	var e Event
	if err := json.Unmarshal(trimmed, &e); err != nil || e.Type == "" {
		log.Malformed++
		return
	}
	log.Events = append(log.Events, e)
}
