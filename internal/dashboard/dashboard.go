package dashboard

import (
	"bytes"
	"embed"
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

const FileName = "dashboard.html"

const DefaultHistoryLimit = store.DefaultRecentLimit

//go:embed template.html dashboard.css localize.js live.js
var pageFiles embed.FS

//go:embed favicon.svg
var faviconSVG []byte

var faviconURL = template.URL("data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(faviconSVG))

var pageTemplate = template.Must(template.ParseFS(pageFiles, "template.html", "*.css", "*.js"))

func Path(repoDir string) string { return filepath.Join(repoDir, FileName) }

type ProviderPause struct {
	Provider    string
	Paused      bool
	Probing     bool
	Reason      string
	ObservedAt  time.Time
	NextAttempt time.Time
	ResetAt     time.Time
	Slots       []int
}

type Input struct {
	Repository   string
	Slots        int
	Snapshot     *store.Snapshot
	Providers    []ProviderPause
	HistoryLimit int
}

func Render(w io.Writer, in Input) error {
	if err := pageTemplate.Execute(w, buildPage(in)); err != nil {
		return fmt.Errorf("render dashboard: %w", err)
	}
	return nil
}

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

type metricView struct {
	Text     string
	Coverage string
	State    string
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

func newRun(r store.RunSummary, slot int) runView {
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
	if slot > 0 {
		v.Slot = strconv.Itoa(slot)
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

type waitingView struct {
	RunID  string
	Target string
	PRURL  string
	Stage  store.Stage
	Since  timeView
}

type page struct {
	Favicon     template.URL
	Repository  string
	GeneratedAt timeView
	Slots       int
	Busy        int
	Active      []runView
	Waiting     []waitingView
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
	Live        bool
	InstanceID  string
	Version     uint64
	RefreshMS   int64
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
		p.Active = append(p.Active, newRun(r, r.CurrentSlot()))
	}
	for _, r := range snap.Waiting {
		p.Waiting = append(p.Waiting, waitingView{
			RunID: r.RunID, Target: target(r), PRURL: r.PRURL,
			Stage: r.Stage, Since: newTime(r.WaitingSince()),
		})
	}
	for i, r := range snap.Recent {
		if i >= limit {
			break
		}
		p.Recent = append(p.Recent, newRun(r, r.Slot))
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

func sortedProviders(in []ProviderPause) []ProviderPause {
	out := append([]ProviderPause(nil), in...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Provider < out[j].Provider })
	return out
}

func copyProviders(p []ProviderPause) []ProviderPause {
	cp := make([]ProviderPause, len(p))
	for i := range p {
		cp[i] = p[i]
		cp[i].Slots = append([]int(nil), p[i].Slots...)
	}
	return cp
}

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
