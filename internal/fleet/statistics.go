package fleet

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"time"

	"dumb-factory/internal/store"
)

type StatisticsExclusion string

const (
	StatisticsNoData      StatisticsExclusion = "no_data"
	StatisticsMissing     StatisticsExclusion = "missing"
	StatisticsUnreadable  StatisticsExclusion = "unreadable"
	StatisticsTooLarge    StatisticsExclusion = "too_large"
	StatisticsDamaged     StatisticsExclusion = "damaged"
	StatisticsUnsupported StatisticsExclusion = "unsupported_version"
	StatisticsOutdated    StatisticsExclusion = "outdated"
	StatisticsTasksFailed StatisticsExclusion = "tasks_write_failed"
)

type RepositoryStatistics struct {
	Name          string
	Daily         store.DailyFile
	Tasks         store.TasksFile
	Limits        []store.ProviderLimits
	Excluded      StatisticsExclusion
	File          string
	RecordedUntil time.Time
}

type StatisticsReader struct {
	poller
	records map[string]*statisticsRecord
}

type statisticsRecord struct {
	state     statisticsFile[store.FactoryState]
	daily     statisticsFile[store.DailyFile]
	tasks     statisticsFile[store.TasksFile]
	limits    statisticsFile[[]store.ProviderLimits]
	result    RepositoryStatistics
	canRetain bool
	foreign   bool
}

type statisticsFile[T any] struct {
	stamp   fileStamp
	value   T
	problem StatisticsExclusion
}

func NewStatisticsReader(stateRoot string, opts Options) *StatisticsReader {
	return &StatisticsReader{poller: newPoller(stateRoot, opts)}
}

func (r *StatisticsReader) Run(ctx context.Context, publish func([]RepositoryStatistics)) {
	r.run(ctx, func() {
		repositories, err := r.Scan()
		r.report(err)
		publish(repositories)
	})
}

func (r *StatisticsReader) Scan() ([]RepositoryStatistics, error) {
	records, err := readRecords(r.dir, r.records, readStatistics, func(rec *statisticsRecord) {
		rec.failed("", StatisticsUnreadable)
	})
	r.records = records
	repositories := make([]RepositoryStatistics, 0, len(records))
	for _, name := range sortedKeys(records) {
		if rec := records[name]; !rec.foreign {
			repositories = append(repositories, rec.result)
		}
	}
	return repositories, err
}

func readStatistics(dir, name string, previous *statisticsRecord) *statisticsRecord {
	rec := &statisticsRecord{result: RepositoryStatistics{Name: name}}
	if previous != nil {
		*rec = *previous
	}
	rec.state.read(filepath.Join(dir, store.StateFileName), store.MaxSharedFileSize, store.DecodeState)
	state := rec.state.value
	if rec.state.stamp != (fileStamp{}) && rec.state.problem != StatisticsTooLarge {
		rec.foreign = foreignState(state, name)
	}
	if rec.foreign {
		return &statisticsRecord{state: rec.state, foreign: true, result: RepositoryStatistics{Name: name}}
	}
	if rec.state.problem == StatisticsMissing && !hasStatistics(dir) {
		return nil
	}
	if state.SchemaVersion > store.StateSchemaVersion {
		rec.state.problem = StatisticsUnsupported
	}
	if rec.state.problem == "" && (state.Repository == "" || state.HeartbeatAt.IsZero() || !representableState(state)) {
		rec.state.problem = StatisticsDamaged
	}
	if rec.state.problem != "" {
		rec.failed(store.StateFileName, rec.state.problem)
		return rec
	}
	rec.daily.read(filepath.Join(dir, store.DailyFileName), store.MaxDailyFileSize, store.DecodeDaily)
	rec.tasks.read(filepath.Join(dir, store.TasksFileName), store.MaxTasksFileSize, store.DecodeTasks)
	rec.checkPair(dir)
	return rec
}

func hasStatistics(dir string) bool {
	for _, file := range []string{store.DailyFileName, store.TasksFileName} {
		if _, err := stampFile(filepath.Join(dir, file)); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return false
}

func (r *statisticsRecord) checkPair(dir string) {
	daily := r.daily.value
	switch {
	case r.daily.problem == StatisticsMissing && r.tasks.problem == StatisticsMissing:
		r.failed("", StatisticsNoData)
	case r.daily.problem != "":
		r.failed(store.DailyFileName, r.daily.problem)
	case !representable(daily.WrittenAt):
		r.failed(store.DailyFileName, StatisticsDamaged)
	case !r.daily.unchanged(filepath.Join(dir, store.DailyFileName)):
		r.failed(store.DailyFileName, StatisticsUnreadable)
	case !daily.TasksWritten:
		r.setResult(RepositoryStatistics{Excluded: StatisticsTasksFailed})
	case r.state.value.HeartbeatAt.Sub(daily.WrittenAt) > store.DailyStaleAfter:
		r.setResult(RepositoryStatistics{Excluded: StatisticsOutdated, RecordedUntil: daily.WrittenAt.UTC()})
	case r.tasks.problem != "":
		r.failed(store.TasksFileName, r.tasks.problem)
	case !r.tasks.unchanged(filepath.Join(dir, store.TasksFileName)):
		r.failed(store.TasksFileName, StatisticsUnreadable)
	default:
		previous := r.limits
		r.limits.read(filepath.Join(dir, store.LimitsFileName), store.MaxSharedFileSize, store.DecodeLimits)
		limits := r.limits.value
		if r.limits.problem == StatisticsUnreadable {
			limits = previous.value
		}
		r.setResult(RepositoryStatistics{Daily: daily, Tasks: r.tasks.value, Limits: limits})
	}
}

func (r *statisticsRecord) setResult(result RepositoryStatistics) {
	result.Name = r.result.Name
	r.result = result
	r.canRetain = true
}

func (r *statisticsRecord) failed(file string, reason StatisticsExclusion) {
	if r.canRetain {
		r.canRetain = false
		return
	}
	r.result = RepositoryStatistics{Name: r.result.Name, Excluded: reason, File: file}
}

func (f *statisticsFile[T]) read(path string, limit int64, decode func([]byte) (T, error)) {
	data, stamp, err := readChanged(path, f.stamp, limit)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		*f = statisticsFile[T]{problem: StatisticsMissing}
	case errors.Is(err, store.ErrSharedFileTooLarge):
		*f = statisticsFile[T]{stamp: stamp, problem: StatisticsTooLarge}
	case err != nil:
		*f = statisticsFile[T]{problem: StatisticsUnreadable}
	case data != nil:
		*f = statisticsFile[T]{stamp: stamp}
		f.value, err = decode(data)
		switch {
		case errors.Is(err, store.ErrNewerDailyFile), errors.Is(err, store.ErrNewerTasksFile):
			f.problem = StatisticsUnsupported
		case err != nil:
			f.problem = StatisticsDamaged
		}
	}
}

func (f *statisticsFile[T]) unchanged(path string) bool {
	stamp, err := stampFile(path)
	return err == nil && stamp == f.stamp
}
