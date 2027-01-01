package fleet

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"dumb-factory/internal/store"
)

type SessionRecords struct {
	Records []store.SessionRecord
	Omitted int
}

type SessionReader struct {
	poller
	files    map[string]sessionFile
	retained bool
}

type sessionFile struct {
	stamp  fileStamp
	record store.SessionRecord
	usable bool
}

func NewSessionReader(stateRoot string, opts Options) *SessionReader {
	return &SessionReader{poller: newPoller(stateRoot, opts)}
}

func (r *SessionReader) Run(ctx context.Context, publish func(SessionRecords)) {
	r.run(ctx, func() {
		records, err := r.Scan()
		r.report(err)
		publish(records)
	})
}

func (r *SessionReader) Scan() (SessionRecords, error) {
	dir := filepath.Join(r.dir, store.SessionsDirName)
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		r.files, r.retained = nil, false
		return SessionRecords{}, nil
	case err != nil:
		if r.retained {
			r.files = nil
		}
		r.retained = true
		return r.collect(), fmt.Errorf("list session records: %w", err)
	}
	names := sortedKeys(r.files)
	for _, entry := range entries {
		if name := entry.Name(); !strings.HasPrefix(name, ".") && strings.HasSuffix(name, store.SessionRecordFileExt) {
			names = append(names, name)
		}
	}
	files := make(map[string]sessionFile, len(names))
	for _, name := range names {
		if _, seen := files[name]; seen {
			continue
		}
		if file, present := readSessionFile(filepath.Join(dir, name), r.files[name]); present {
			files[name] = file
		}
	}
	r.files, r.retained = files, false
	return r.collect(), nil
}

func readSessionFile(path string, previous sessionFile) (sessionFile, bool) {
	provider, id, named := strings.Cut(strings.TrimSuffix(filepath.Base(path), store.SessionRecordFileExt), "-")
	if !named || !store.ValidSessionProvider(provider) || !store.ValidSessionID(id) {
		_, err := os.Lstat(path)
		return sessionFile{}, !errors.Is(err, fs.ErrNotExist)
	}
	data, stamp, err := readChanged(path, previous.stamp, store.MaxSessionRecordFileSize)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return sessionFile{}, false
	case err != nil:
		return sessionFile{}, true
	case data == nil:
		return previous, true
	}
	record, err := store.DecodeSessionRecord(data)
	usable := err == nil && record.Provider == provider && record.SessionID == id
	return sessionFile{stamp: stamp, record: record, usable: usable}, true
}

func (r *SessionReader) collect() SessionRecords {
	result := SessionRecords{Records: []store.SessionRecord{}}
	for _, name := range sortedKeys(r.files) {
		if file := r.files[name]; file.usable {
			result.Records = append(result.Records, cloneSessionRecord(file.record))
		} else {
			result.Omitted++
		}
	}
	return result
}

func cloneSessionRecord(record store.SessionRecord) store.SessionRecord {
	record.Tasks = slices.Clone(record.Tasks)
	record.Usage = slices.Clone(record.Usage)
	for i := range record.Usage {
		usage := &record.Usage[i]
		usage.InputTokens = cloneValue(usage.InputTokens)
		usage.OutputTokens = cloneValue(usage.OutputTokens)
		usage.CacheReadTokens = cloneValue(usage.CacheReadTokens)
		usage.CacheWriteTokens = cloneValue(usage.CacheWriteTokens)
		usage.ReasoningTokens = cloneValue(usage.ReasoningTokens)
		usage.CostUSD = cloneValue(usage.CostUSD)
	}
	return record
}
