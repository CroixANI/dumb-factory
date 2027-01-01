package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	"dumb-factory/internal/repoid"
)

const SessionRecordVersion = 1

const MaxSessionRecordFileSize = 1 << 20

const sessionDayLayout = "2006-01-02"

const (
	SessionProviderClaude = "claude"
	SessionProviderCodex  = "codex"
)

var sessionCategories = []string{"planning", "orchestration", "coding", "review", "operations", "other"}

var (
	ErrInvalidSessionRecord     = errors.New("invalid session record")
	ErrUnsupportedSessionRecord = errors.New("unsupported session record version")
)

var (
	sessionIDPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	sessionModelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@+\[\]-]{0,127}$`)
)

var (
	sessionRecordRequiredKeys = []string{"version", "provider", "session_id", "category", "tasks", "recorded_at", "partial", "approximate_days", "usage"}
	sessionRecordOptionalKeys = []string{"repository"}
	sessionUsageRequiredKeys  = []string{"day", "model"}
	sessionUsageOptionalKeys  = []string{"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens", "reasoning_tokens", "cost_usd"}
)

type SessionTokens struct {
	InputTokens      *int64 `json:"input_tokens,omitempty"`
	OutputTokens     *int64 `json:"output_tokens,omitempty"`
	CacheReadTokens  *int64 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int64 `json:"cache_write_tokens,omitempty"`
	ReasoningTokens  *int64 `json:"reasoning_tokens,omitempty"`
}

type SessionUsage struct {
	Day   string `json:"day"`
	Model string `json:"model"`
	SessionTokens
	CostUSD *float64 `json:"cost_usd,omitempty"`
}

type SessionRecord struct {
	Version         int            `json:"version"`
	Provider        string         `json:"provider"`
	SessionID       string         `json:"session_id"`
	Category        string         `json:"category"`
	Tasks           []string       `json:"tasks"`
	Repository      string         `json:"repository,omitempty"`
	RecordedAt      time.Time      `json:"recorded_at"`
	Partial         bool           `json:"partial"`
	ApproximateDays bool           `json:"approximate_days"`
	Usage           []SessionUsage `json:"usage"`
}

func ValidSessionProvider(provider string) bool {
	return provider == SessionProviderClaude || provider == SessionProviderCodex
}

func ValidSessionCategory(category string) bool {
	return slices.Contains(sessionCategories, category)
}

func SessionCategories() []string {
	return slices.Clone(sessionCategories)
}

func ValidSessionID(id string) bool {
	return sessionIDPattern.MatchString(id)
}

func SessionDay(t time.Time) string {
	return t.UTC().Format(sessionDayLayout)
}

func (t SessionTokens) counts() []*int64 {
	return []*int64{t.InputTokens, t.OutputTokens, t.CacheReadTokens, t.CacheWriteTokens, t.ReasoningTokens}
}

func (t SessionTokens) measured() bool {
	return slices.ContainsFunc(t.counts(), func(count *int64) bool { return count != nil })
}

func (t SessionTokens) valid() bool {
	if slices.ContainsFunc(t.counts(), func(count *int64) bool { return count != nil && *count < 0 }) {
		return false
	}
	if t.InputTokens != nil {
		input, cacheRead, cacheWrite := *t.InputTokens, knownCount(t.CacheReadTokens), knownCount(t.CacheWriteTokens)
		if cacheRead > input || cacheWrite > input-cacheRead {
			return false
		}
	}
	return t.ReasoningTokens == nil || t.OutputTokens == nil || *t.ReasoningTokens <= *t.OutputTokens
}

func knownCount(count *int64) int64 {
	if count == nil {
		return 0
	}
	return *count
}

func (u SessionUsage) validate() error {
	day, err := time.Parse(sessionDayLayout, u.Day)
	if err != nil || day.Format(sessionDayLayout) != u.Day {
		return invalidSessionField("day")
	}
	if !sessionModelPattern.MatchString(u.Model) {
		return invalidSessionField("model")
	}
	if !u.valid() || (!u.measured() && u.CostUSD == nil) {
		return invalidSessionField("tokens")
	}
	if u.CostUSD != nil && (math.IsNaN(*u.CostUSD) || math.IsInf(*u.CostUSD, 0) || *u.CostUSD < 0) {
		return invalidSessionField("cost_usd")
	}
	return nil
}

func (r SessionRecord) Validate() error {
	if r.Version != SessionRecordVersion {
		return fmt.Errorf("%w %d", ErrUnsupportedSessionRecord, r.Version)
	}
	switch {
	case !ValidSessionProvider(r.Provider):
		return invalidSessionField("provider")
	case !ValidSessionID(r.SessionID):
		return invalidSessionField("session_id")
	case !ValidSessionCategory(r.Category):
		return invalidSessionField("category")
	case !validSessionTasks(r.Tasks):
		return invalidSessionField("tasks")
	case r.Repository != "" && !repoid.Valid(r.Repository):
		return invalidSessionField("repository")
	case r.RecordedAt.IsZero() || r.RecordedAt.Location() != time.UTC:
		return invalidSessionField("recorded_at")
	case len(r.Usage) == 0:
		return invalidSessionField("usage")
	}
	for i, u := range r.Usage {
		if err := u.validate(); err != nil {
			return err
		}
		if i > 0 && !sessionUsageBefore(r.Usage[i-1], u) {
			return invalidSessionField("usage")
		}
	}
	return nil
}

func EncodeSessionRecord(r SessionRecord) ([]byte, error) {
	r.RecordedAt = r.RecordedAt.UTC()
	if r.Tasks == nil {
		r.Tasks = []string{}
	}
	if err := r.Validate(); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode session record: %w", err)
	}
	data = append(data, '\n')
	if len(data) > MaxSessionRecordFileSize {
		return nil, invalidSessionField("size")
	}
	return data, nil
}

func DecodeSessionRecord(data []byte) (SessionRecord, error) {
	if len(data) > MaxSessionRecordFileSize {
		return SessionRecord{}, invalidSessionField("size")
	}
	if !utf8.Valid(data) {
		return SessionRecord{}, invalidSessionField("encoding")
	}
	var header struct {
		Version *int `json:"version"`
	}
	if err := json.Unmarshal(data, &header); err != nil || header.Version == nil {
		return SessionRecord{}, invalidSessionField("version")
	}
	if *header.Version != SessionRecordVersion {
		return SessionRecord{}, fmt.Errorf("%w %d", ErrUnsupportedSessionRecord, *header.Version)
	}
	fields, err := exactSessionObject(data, sessionRecordRequiredKeys, sessionRecordOptionalKeys)
	if err != nil {
		return SessionRecord{}, err
	}
	var usage []json.RawMessage
	if err := json.Unmarshal(fields["usage"], &usage); err != nil {
		return SessionRecord{}, invalidSessionField("usage")
	}
	for _, entry := range usage {
		if _, err := exactSessionObject(entry, sessionUsageRequiredKeys, sessionUsageOptionalKeys); err != nil {
			return SessionRecord{}, err
		}
	}
	var r SessionRecord
	if err := json.Unmarshal(data, &r); err != nil {
		return SessionRecord{}, invalidSessionField("types")
	}
	if err := r.Validate(); err != nil {
		return SessionRecord{}, err
	}
	return r, nil
}

func exactSessionObject(data []byte, required, optional []string) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil, invalidSessionField("object")
	}
	fields := make(map[string]json.RawMessage, len(required)+len(optional))
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, invalidSessionField("object")
		}
		if _, seen := fields[key]; seen {
			return nil, invalidSessionField("duplicate key")
		}
		if !slices.Contains(required, key) && !slices.Contains(optional, key) {
			return nil, invalidSessionField("unknown key")
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, invalidSessionField("object")
		}
		if string(raw) == "null" {
			return nil, invalidSessionField(key)
		}
		fields[key] = raw
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return nil, invalidSessionField("object")
	}
	for _, key := range required {
		if _, ok := fields[key]; !ok {
			return nil, invalidSessionField(key)
		}
	}
	return fields, nil
}

func validSessionTasks(tasks []string) bool {
	for i, task := range tasks {
		if task == "" || !utf8.ValidString(task) {
			return false
		}
		if i > 0 && tasks[i-1] >= task {
			return false
		}
	}
	return true
}

func sessionUsageBefore(a, b SessionUsage) bool {
	if a.Day != b.Day {
		return a.Day < b.Day
	}
	return a.Model < b.Model
}

func invalidSessionField(field string) error {
	return fmt.Errorf("%w: %s", ErrInvalidSessionRecord, field)
}
