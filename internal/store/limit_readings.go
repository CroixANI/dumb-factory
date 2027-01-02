package store

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"time"
)

const (
	LimitsFileName      = "limits.json"
	LimitsSchemaVersion = 1
)

var limitDurations = []struct {
	kind    string
	seconds int64
}{
	{LimitWindow5h, LimitWindow5hSeconds},
	{LimitWindowWeekly, LimitWindowWeeklySeconds},
}

type limitsFile struct {
	SchemaVersion  int              `json:"schema_version"`
	ProviderLimits []ProviderLimits `json:"provider_limits"`
}

func (s *Store) LimitsPath() string { return filepath.Join(s.dir, LimitsFileName) }

func (s *Store) WriteLimits(limits []ProviderLimits) error {
	data, err := json.MarshalIndent(limitsFile{SchemaVersion: LimitsSchemaVersion, ProviderLimits: CloneProviderLimits(limits)}, "", "  ")
	if err != nil {
		return fmt.Errorf("encode provider limits: %w", err)
	}
	return WriteSharedFileAtomic(s.LimitsPath(), append(data, '\n'))
}

func (s *Store) ReadLimits() ([]ProviderLimits, error) {
	data, err := os.ReadFile(s.LimitsPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read provider limits: %w", err)
	}
	return DecodeLimits(data)
}

func DecodeLimits(data []byte) ([]ProviderLimits, error) {
	var version struct {
		SchemaVersion int `json:"schema_version"`
	}
	if err := json.Unmarshal(data, &version); err != nil {
		return nil, fmt.Errorf("decode provider limits: %w", err)
	}
	if version.SchemaVersion > LimitsSchemaVersion {
		return nil, fmt.Errorf("provider limits: unsupported schema version %d", version.SchemaVersion)
	}
	var file limitsFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("decode provider limits: %w", err)
	}
	return normalizeLimits(file.ProviderLimits), nil
}

func normalizeLimits(in []ProviderLimits) []ProviderLimits {
	out := CloneProviderLimits(in)
	for i := range out {
		out[i].Windows = knownWindows(out[i].Windows)
	}
	out = slices.DeleteFunc(out, func(l ProviderLimits) bool {
		return l.Provider == "" || l.ObservedAt.IsZero() || len(l.Windows) == 0
	})
	slices.SortStableFunc(out, func(a, b ProviderLimits) int {
		if a.Provider != b.Provider {
			return cmp.Compare(a.Provider, b.Provider)
		}
		if a.Group != b.Group {
			return cmp.Compare(a.Group, b.Group)
		}
		return b.ObservedAt.Compare(a.ObservedAt)
	})
	return slices.CompactFunc(out, func(a, b ProviderLimits) bool {
		return a.Provider == b.Provider && a.Group == b.Group
	})
}

func knownWindows(in []LimitWindow) []LimitWindow {
	out := make([]LimitWindow, 0, len(limitDurations))
	for _, known := range limitDurations {
		i := slices.IndexFunc(in, func(w LimitWindow) bool {
			return w.Kind == known.kind && (w.UsedPercent != nil || w.ResetsAt != nil)
		})
		if i < 0 {
			continue
		}
		w := in[i]
		w.DurationSeconds = known.seconds
		out = append(out, w)
	}
	return out
}

func replaceLimits(stored, reading []ProviderLimits, now time.Time) ([]ProviderLimits, bool) {
	if olderLimitReading(stored, reading[0], now) {
		return stored, false
	}
	provider := reading[0].Provider
	merged := make([]ProviderLimits, 0, len(stored)+len(reading))
	for _, l := range stored {
		if l.Provider != provider {
			merged = append(merged, l)
		}
	}
	return normalizeLimits(append(merged, reading...)), true
}

func olderLimitReading(stored []ProviderLimits, reading ProviderLimits, now time.Time) bool {
	return slices.ContainsFunc(stored, func(l ProviderLimits) bool {
		return l.Provider == reading.Provider && reading.ObservedAt.Before(l.ObservedAt) && !l.ObservedAt.After(now)
	})
}

func sameLimits(a, b []ProviderLimits) bool {
	return slices.EqualFunc(a, b, func(x, y ProviderLimits) bool {
		x.ObservedAt, y.ObservedAt = time.Time{}, time.Time{}
		return reflect.DeepEqual(x, y)
	})
}
