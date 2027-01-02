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
	"time"

	"dumb-factory/internal/repoid"
	"dumb-factory/internal/store"
)

const PollInterval = 2 * time.Second

type Options struct {
	Now      func() time.Time
	Warn     func(error)
	Interval time.Duration
}

type Reader struct {
	poller
	records map[string]*record
}

type poller struct {
	dir     string
	opts    Options
	failing bool
}

type record struct {
	reportPath     string
	foreign        bool
	readable       bool
	stateRetained  bool
	state          store.FactoryState
	stateStamp     fileStamp
	limits         []store.ProviderLimits
	limitsRetained bool
	limitsStamp    fileStamp
}

type fileStamp struct {
	size    int64
	modTime time.Time
}

func NewReader(stateRoot string, opts Options) *Reader {
	return &Reader{poller: newPoller(stateRoot, opts)}
}

func newPoller(stateRoot string, opts Options) poller {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Warn == nil {
		opts.Warn = func(error) {}
	}
	if opts.Interval <= 0 {
		opts.Interval = PollInterval
	}
	return poller{dir: filepath.Join(stateRoot, store.AppDirName), opts: opts}
}

func (r *Reader) Run(ctx context.Context, publish func(*Snapshot)) {
	r.run(ctx, func() {
		snap, err := r.Scan()
		r.report(err)
		publish(snap)
	})
}

func (r *poller) run(ctx context.Context, scan func()) {
	ticker := time.NewTicker(r.opts.Interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		scan()
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

func (r *poller) report(err error) {
	switch {
	case err != nil && !r.failing:
		r.opts.Warn(fmt.Errorf("fleet state is incomplete: %w", err))
	case err == nil && r.failing:
		r.opts.Warn(errors.New("fleet state is complete again"))
	}
	r.failing = err != nil
}

func (r *Reader) Scan() (*Snapshot, error) {
	records, err := readRecords(r.dir, r.records, readRecord, func(rec *record) {
		rec.keepStateOnce()
		rec.keepLimitsOnce()
	})
	r.records = records
	return buildSnapshot(records, r.opts.Now()), err
}

func readRecords[T any](dir string, previous map[string]*T, read func(string, string, *T) *T, retain func(*T)) (map[string]*T, error) {
	records := map[string]*T{}
	keep := func(prefix string) {
		for repository, last := range previous {
			if strings.HasPrefix(repository, prefix) {
				rec := *last
				retain(&rec)
				records[repository] = &rec
			}
		}
	}
	owners, err := directories(dir, repoid.ValidOwner)
	if errors.Is(err, fs.ErrNotExist) {
		return records, nil
	}
	if err != nil {
		keep("")
		return records, fmt.Errorf("list state directory: %w", err)
	}
	var failures []error
	for _, owner := range owners {
		names, err := directories(filepath.Join(dir, owner), repoid.ValidName)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("list repositories of %s: %w", owner, err))
			keep(owner + "/")
			continue
		}
		for _, name := range names {
			repository := owner + "/" + name
			if rec := read(filepath.Join(dir, owner, name), repository, previous[repository]); rec != nil {
				records[repository] = rec
			}
		}
	}
	return records, errors.Join(failures...)
}

func directories(dir string, valid func(string) bool) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if info, statErr := os.Stat(dir); statErr == nil && !info.IsDir() {
			return nil, fmt.Errorf("%s is not a directory", dir)
		}
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if name := entry.Name(); entry.IsDir() && valid(name) && name == strings.ToLower(name) {
			names = append(names, name)
		}
	}
	return names, nil
}

func readRecord(dir, repository string, previous *record) *record {
	if previous == nil {
		previous = &record{}
	}
	rec := *previous
	rec.reportPath = filepath.Join(dir, store.ReportFileName)
	data, stamp, err := readChanged(filepath.Join(dir, store.StateFileName), previous.stateStamp, store.MaxSharedFileSize)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		rec.keepStateOnce()
	case data != nil:
		rec.decodeState(data, stamp, repository)
	}
	if !rec.foreign {
		rec.readLimits(dir)
	}
	return &rec
}

func (r *record) keepStateOnce() {
	r.stateStamp = fileStamp{}
	r.readable = r.readable && !r.stateRetained
	r.stateRetained = true
}

func (r *record) keepLimitsOnce() {
	r.limitsStamp = fileStamp{}
	if r.limitsRetained {
		r.limits = nil
	}
	r.limitsRetained = true
}

func (r *record) setLimits(limits []store.ProviderLimits, stamp fileStamp) {
	r.limits, r.limitsStamp, r.limitsRetained = limits, stamp, false
}

func (r *record) decodeState(data []byte, stamp fileStamp, repository string) {
	state, err := store.DecodeState(data)
	r.state, r.stateStamp = state, stamp
	r.readable, r.stateRetained = err == nil && state.Repository != "" && representableState(state), false
	r.foreign = foreignState(state, repository)
	if r.foreign {
		r.setLimits(nil, fileStamp{})
	}
}

func foreignState(state store.FactoryState, repository string) bool {
	return state.Repository != "" && !strings.EqualFold(strings.TrimSpace(state.Repository), repository)
}

func (r *record) readLimits(dir string) {
	data, stamp, err := readChanged(filepath.Join(dir, store.LimitsFileName), r.limitsStamp, store.MaxSharedFileSize)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		r.setLimits(nil, fileStamp{})
	case err != nil:
		r.keepLimitsOnce()
	case data != nil:
		limits, err := store.DecodeLimits(data)
		if err != nil {
			limits = nil
		}
		limits = slices.DeleteFunc(limits, func(l store.ProviderLimits) bool { return !representableReading(l) })
		r.setLimits(limits, stamp)
	}
}

func representable(t time.Time) bool {
	year := t.UTC().Year()
	return year >= 0 && year <= 9999
}

func representableState(st store.FactoryState) bool {
	return representable(st.HeartbeatAt) && !slices.ContainsFunc(st.Providers, func(p store.ProviderAvailability) bool {
		return p.NextAttempt != nil && !representable(*p.NextAttempt)
	})
}

func representableReading(l store.ProviderLimits) bool {
	return representable(l.ObservedAt) && !slices.ContainsFunc(l.Windows, func(w store.LimitWindow) bool {
		return w.ResetsAt != nil && !representable(*w.ResetsAt)
	})
}

func stampFile(path string) (fileStamp, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return fileStamp{}, err
	}
	return fileStamp{size: info.Size(), modTime: info.ModTime()}, nil
}

func readChanged(path string, known fileStamp, limit int64) ([]byte, fileStamp, error) {
	stamp, err := stampFile(path)
	if err != nil {
		return nil, fileStamp{}, err
	}
	if stamp == known {
		return nil, stamp, nil
	}
	if stamp.size > limit {
		return nil, stamp, store.ErrSharedFileTooLarge
	}
	data, err := store.ReadSharedFileUpTo(path, limit)
	return data, stamp, err
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func cloneValue[T any](v *T) *T {
	if v == nil {
		return nil
	}
	copied := *v
	return &copied
}
