package store

import (
	"errors"
	"slices"
	"time"
)

var (
	ErrSessionCategoryRequired = errors.New("a category is required for the first recording of a session")
	ErrNoSessionUsage          = errors.New("no readable session usage")
)

type SessionReading struct {
	Category        string
	SetTasks        bool
	Tasks           []string
	Repository      string
	RecordedAt      time.Time
	Partial         bool
	ApproximateDays bool
	Usage           []SessionUsage
}

type SessionRecordResult struct {
	Record           SessionRecord
	KeptEarlierUsage bool
}

func (l *SessionLock) Record(reading SessionReading) (SessionRecordResult, error) {
	if len(reading.Usage) == 0 {
		return SessionRecordResult{}, ErrNoSessionUsage
	}
	stored, found, err := l.Read()
	if err != nil {
		return SessionRecordResult{}, err
	}
	if !found && reading.Category == "" {
		return SessionRecordResult{}, ErrSessionCategoryRequired
	}
	result, err := mergeSessionReading(l.provider, l.sessionID, stored, found, reading)
	if err != nil {
		return SessionRecordResult{}, err
	}
	if err := l.Replace(result.Record); err != nil {
		return SessionRecordResult{}, err
	}
	return result, nil
}

func mergeSessionReading(provider, sessionID string, stored SessionRecord, found bool, reading SessionReading) (SessionRecordResult, error) {
	next := SessionRecord{
		Version:         SessionRecordVersion,
		Provider:        provider,
		SessionID:       sessionID,
		Category:        reading.Category,
		Tasks:           normalizedSessionTasks(reading.Tasks),
		Repository:      reading.Repository,
		RecordedAt:      reading.RecordedAt.UTC(),
		Partial:         reading.Partial,
		ApproximateDays: reading.ApproximateDays,
		Usage:           slices.Clone(reading.Usage),
	}
	if found {
		if next.Category == "" {
			next.Category = stored.Category
		}
		if !reading.SetTasks {
			next.Tasks = slices.Clone(stored.Tasks)
		}
		if next.Repository == "" {
			next.Repository = stored.Repository
		}
	}
	if err := next.Validate(); err != nil {
		return SessionRecordResult{}, err
	}
	if !found || sessionUsageTokens(reading.Usage) >= sessionUsageTokens(stored.Usage) {
		return SessionRecordResult{Record: next}, nil
	}
	next.Usage = slices.Clone(stored.Usage)
	next.Partial = true
	next.ApproximateDays = stored.ApproximateDays
	return SessionRecordResult{Record: next, KeptEarlierUsage: true}, nil
}

func normalizedSessionTasks(tasks []string) []string {
	normalized := append([]string{}, tasks...)
	slices.Sort(normalized)
	return slices.Compact(normalized)
}

func sessionUsageTokens(usage []SessionUsage) int64 {
	var total int64
	for _, u := range usage {
		total += knownCount(u.InputTokens) + knownCount(u.OutputTokens)
	}
	return total
}
