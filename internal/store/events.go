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

const MaxEventLineBytes = 1 << 20

type EventLog struct {
	Events    []Event
	Malformed int
	Oversized int
	TornTail  bool
}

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

func eventLine(line []byte, torn bool) []byte {
	line = append(line, '\n')
	if torn {
		return append([]byte{'\n'}, line...)
	}
	return line
}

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
