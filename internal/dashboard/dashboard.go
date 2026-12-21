// Package dashboard renders the self-contained progress and cost dashboard
// from immutable telemetry snapshots. The page embeds its HTML, CSS and
// vanilla JavaScript, needs no network access and never includes transcript
// content: runs link to their log files by path only.
package dashboard

import (
	"bytes"
	_ "embed" // for the embedded template and icon
	"encoding/base64"
	"fmt"
	"html/template"
	"io"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/store"
)

// FileName is the static dashboard file in the repository telemetry
// directory.
const FileName = "dashboard.html"

// DefaultHistoryLimit bounds the finished runs shown on the page. The full
// history stays on disk.
const DefaultHistoryLimit = store.DefaultRecentLimit

//go:embed template.html
var templateHTML string

//go:embed favicon.svg
var faviconSVG []byte

// Only the embedded asset is trusted as a data URL.
var faviconURL = template.URL("data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(faviconSVG))

var pageTemplate = template.Must(template.New("dashboard").Parse(templateHTML))

// Path returns the path of dashboard.html inside a repository telemetry
// directory.
func Path(repoDir string) string { return filepath.Join(repoDir, FileName) }

// ProviderPause is a sanitized provider availability notice. One notice
// describes a provider shared by every affected slot. It carries no harness
// output, prompts or transcript paths.
type ProviderPause struct {
	// Provider is the canonical provider name.
	Provider string
	// Paused reports whether new calls are suspended. A notice with Paused
	// false records an observed recovery.
	Paused bool
	// Probing reports whether a recovery probe was in flight.
	Probing bool
	// Reason is the sanitized quota reason category.
	Reason string
	// ObservedAt is when this provider state was last observed.
	ObservedAt time.Time
	// NextAttempt is the absolute time of the next admitted attempt, zero
	// when unknown or after recovery.
	NextAttempt time.Time
	// ResetAt is the provider-reported reset time, zero when unknown.
	ResetAt time.Time
	// Slots lists the affected slots.
	Slots []int
}

// Input is everything rendered on one page.
type Input struct {
	// Repository is the normalized owner/repo.
	Repository string
	// Slots is the configured slot capacity; zero hides idle capacity.
	Slots int
	// Snapshot is the telemetry snapshot to render. Nil renders an empty
	// page.
	Snapshot *store.Snapshot
	// Providers lists provider availability notices.
	Providers []ProviderPause
	// HistoryLimit bounds the finished runs shown (DefaultHistoryLimit when
	// zero or negative).
	HistoryLimit int
}

// Render writes the dashboard page for in to w.
func Render(w io.Writer, in Input) error {
	if err := pageTemplate.Execute(w, buildPage(in)); err != nil {
		return fmt.Errorf("render dashboard: %w", err)
	}
	return nil
}

// WriteFile renders in and atomically replaces path, so browsers never see a
// partial page.
func WriteFile(path string, in Input) error {
	var buf bytes.Buffer
	if err := Render(&buf, in); err != nil {
		return err
	}
	if err := store.WriteFileAtomic(path, buf.Bytes()); err != nil {
		return fmt.Errorf("write dashboard: %w", err)
	}
	return nil
}

// timeView is a timestamp rendered as observed: an absolute UTC value that
// the page may reformat in the viewer's local zone.
type timeView struct {
	ISO  string
	Text string
}

func newTime(t time.Time) timeView {
	if t.IsZero() {
		return timeView{}
	}
	u := t.UTC()
	return timeView{ISO: u.Format(time.RFC3339), Text: u.Format("2006-01-02 15:04:05 UTC")}
}

func newTimePtr(t *time.Time) timeView {
	if t == nil {
		return timeView{}
	}
	return newTime(*t)
}

// metricView is one usage metric with its sample coverage.
type metricView struct {
	Text     string
	Coverage string
	// State is "unknown", "partial" or "complete".
	State string
}

func costMetric(m store.Metric[float64]) metricView {
	v := coverage(m.Measured, m.Eligible)
	if m.Total != nil {
		v.Text = "$" + strconv.FormatFloat(*m.Total, 'f', 4, 64)
	}
	return v
}

func countMetric(m store.Metric[int64]) metricView {
	v := coverage(m.Measured, m.Eligible)
	if m.Total != nil {
		v.Text = strconv.FormatInt(*m.Total, 10)
	}
	return v
}

func coverage(measured, eligible int) metricView {
	v := metricView{Text: "unknown", Coverage: fmt.Sprintf("%d/%d measured", measured, eligible)}
	switch {
	case measured == 0:
		v.State = "unknown"
	case measured < eligible:
		v.State = "partial"
	default:
		v.State = "complete"
	}
	return v
}

type usageView struct {
	Key      string
	Steps    int
	AvgTime  string
	Cost     metricView
	Input    metricView
	Output   metricView
	Duration string
}

func newUsage(key string, u store.Usage) usageView {
	if key == "" {
		key = "(unknown)"
	}
	return usageView{
		Key:      key,
		Steps:    u.Steps,
		AvgTime:  formatDuration(u.AvgDurationMS),
		Duration: formatDuration(u.DurationMS),
		Cost:     costMetric(u.CostUSD),
		Input:    countMetric(u.InputTokens),
		Output:   countMetric(u.OutputTokens),
	}
}

type usageTable struct {
	Title string
	Rows  []usageView
}

type runView struct {
	RunID    string
	Target   string
	Slot     string
	Stage    string
	Status   string
	Provider string
	Branch   string
	PRURL    string
	Started  timeView
	Updated  timeView
	Finished timeView
	Duration string
	Progress string
	Turn     int
	Summary  string
	Logs     []string
	Cost     metricView
	Tokens   string
}

func newRun(r store.RunSummary) runView {
	u := store.Aggregate([]store.RunSummary{r}).Usage
	v := runView{
		RunID:    r.RunID,
		Target:   target(r),
		Stage:    string(r.Stage),
		Status:   string(r.Status),
		Branch:   r.Branch,
		PRURL:    r.PRURL,
		Started:  newTime(r.StartedAt),
		Updated:  newTime(r.UpdatedAt),
		Finished: newTimePtr(r.FinishedAt),
		Progress: r.ProgressNote,
		Turn:     r.CurrentTurn,
		Summary:  r.Summary,
		Cost:     costMetric(u.CostUSD),
		Tokens:   tokenText(u),
	}
	if r.Slot > 0 {
		v.Slot = strconv.Itoa(r.Slot)
	}
	if v.Status == "" {
		v.Status = "unknown"
	}
	if r.DurationMS > 0 {
		v.Duration = formatDuration(r.DurationMS)
	}
	seen := map[string]bool{}
	for _, st := range r.Steps {
		if st.Provider != "" {
			v.Provider = st.Provider
		}
		// Only the path of a transcript is shown; its content never is.
		if st.LogFile != "" && !seen[st.LogFile] {
			seen[st.LogFile] = true
			v.Logs = append(v.Logs, st.LogFile)
		}
	}
	return v
}

func tokenText(u store.Usage) string {
	in, out := countMetric(u.InputTokens), countMetric(u.OutputTokens)
	return in.Text + " in / " + out.Text + " out"
}

func target(r store.RunSummary) string {
	switch {
	case r.IssueNumber > 0:
		return "#" + strconv.Itoa(r.IssueNumber)
	case r.ArchiveChange != "":
		return "archive " + r.ArchiveChange
	case r.Kind != "":
		return r.Kind
	default:
		return "(unknown)"
	}
}

type pauseView struct {
	Provider    string
	Status      string
	Reason      string
	Observed    timeView
	NextAttempt timeView
	ResetAt     timeView
	Slots       string
}

func newPause(p ProviderPause) pauseView {
	v := pauseView{
		Provider:    p.Provider,
		Reason:      p.Reason,
		Observed:    newTime(p.ObservedAt),
		NextAttempt: newTime(p.NextAttempt),
		ResetAt:     newTime(p.ResetAt),
	}
	switch {
	case !p.Paused:
		v.Status = "recovered"
	case p.Probing:
		v.Status = "probing"
	default:
		v.Status = "paused"
	}
	slots := append([]int(nil), p.Slots...)
	sort.Ints(slots)
	parts := make([]string, 0, len(slots))
	for i, s := range slots {
		if i > 0 && s == slots[i-1] {
			continue
		}
		parts = append(parts, strconv.Itoa(s))
	}
	v.Slots = strings.Join(parts, ", ")
	return v
}

type page struct {
	Favicon     template.URL
	Repository  string
	GeneratedAt timeView
	Slots       int
	Busy        int
	Active      []runView
	Recent      []runView
	Finished    int
	Runs        store.RunCounts
	Total       usageView
	ByProvider  usageTable
	ByModel     usageTable
	ByRole      usageTable
	Paused      []pauseView
	Recovered   []pauseView
	Health      store.TelemetryHealth
	// Live marks a page served by a running factory; it refreshes itself
	// and counts down to provider deadlines.
	Live      bool
	Version   uint64
	RefreshMS int64
}

func buildPage(in Input) page {
	snap := in.Snapshot
	if snap == nil {
		snap = &store.Snapshot{}
	}
	limit := in.HistoryLimit
	if limit <= 0 {
		limit = DefaultHistoryLimit
	}
	p := page{
		Favicon:     faviconURL,
		Repository:  in.Repository,
		GeneratedAt: newTime(snap.GeneratedAt),
		Slots:       in.Slots,
		Busy:        len(snap.Active),
		Runs:        snap.Aggregates.Runs,
		Finished:    snap.Aggregates.Runs.Total - snap.Aggregates.Runs.Running,
		Total:       newUsage("all steps", snap.Aggregates.Usage),
		Health:      snap.Health,
		ByProvider:  usageTable{Title: "Provider"},
		ByModel:     usageTable{Title: "Provider / model"},
		ByRole:      usageTable{Title: "Role"},
	}
	if p.Finished < len(snap.Recent) {
		p.Finished = len(snap.Recent)
	}
	for _, r := range snap.Active {
		p.Active = append(p.Active, newRun(r))
	}
	for i, r := range snap.Recent {
		if i >= limit {
			break
		}
		p.Recent = append(p.Recent, newRun(r))
	}
	for _, k := range snap.Aggregates.ByProvider {
		p.ByProvider.Rows = append(p.ByProvider.Rows, newUsage(k.Key, k.Usage))
	}
	for _, m := range snap.Aggregates.ByModel {
		key := m.Provider + " / " + m.Model
		if m.Provider == "" && m.Model == "" {
			key = ""
		}
		p.ByModel.Rows = append(p.ByModel.Rows, newUsage(key, m.Usage))
	}
	for _, k := range snap.Aggregates.ByRole {
		p.ByRole.Rows = append(p.ByRole.Rows, newUsage(k.Key, k.Usage))
	}
	for _, pp := range sortedProviders(in.Providers) {
		if pp.Paused {
			p.Paused = append(p.Paused, newPause(pp))
		} else {
			p.Recovered = append(p.Recovered, newPause(pp))
		}
	}
	return p
}

// sortedProviders returns the notices ordered by provider name without
// modifying the input.
func sortedProviders(in []ProviderPause) []ProviderPause {
	out := append([]ProviderPause(nil), in...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Provider < out[j].Provider })
	return out
}

// copyProviders deep-copies notices so callers may reuse their slices.
func copyProviders(p []ProviderPause) []ProviderPause {
	cp := make([]ProviderPause, len(p))
	for i := range p {
		cp[i] = p[i]
		cp[i].Slots = append([]int(nil), p[i].Slots...)
	}
	return cp
}

// formatDuration renders milliseconds as a compact duration.
func formatDuration(ms int64) string {
	if ms <= 0 {
		return "0s"
	}
	d := time.Duration(ms) * time.Millisecond
	if d < time.Second {
		return d.String()
	}
	return d.Round(time.Second).String()
}
