package dashboard

import (
	"bytes"
	"embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"io"
	"path/filepath"
	"strconv"
	"time"

	"dumb-factory/internal/store"
)

const FileName = "dashboard.html"

const DefaultHistoryLimit = store.DefaultRecentLimit

//go:embed template.html now.html history.html usage.html factory-panel.css dashboard.css theme.js localize.js rail.js tabs.js history.js usage.js task.js pages.js live.js
var pageFiles embed.FS

//go:embed favicon.svg
var faviconSVG []byte

var faviconURL = template.URL("data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(faviconSVG))

var pageTemplate = template.Must(template.ParseFS(pageFiles, "template.html", "now.html", "history.html", "usage.html", "*.css", "*.js"))

func Path(repoDir string) string { return filepath.Join(repoDir, FileName) }

type Input struct {
	Repository   string
	Slots        int
	Snapshot     *store.Snapshot
	Providers    []ProviderPause
	HistoryLimit int
	live         bool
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
	ISO   string
	Text  string
	Short string
}

func newTime(t time.Time) timeView {
	if t.IsZero() {
		return timeView{}
	}
	u := t.UTC()
	return timeView{ISO: u.Format(time.RFC3339), Text: u.Format("2006-01-02 15:04:05 UTC"), Short: u.Format("Jan 2, 2006, 15:04 UTC")}
}

func newTimePtr(t *time.Time) timeView {
	if t == nil {
		return timeView{}
	}
	return newTime(*t)
}

type metricView struct {
	Exact    string
	Text     string
	Coverage string
	State    string
	Measured int
	Eligible int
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
		v.Text, v.Exact = compactCount(*m.Total), exactCount(*m.Total)
	}
	return v
}

func coverage(measured, eligible int) metricView {
	v := metricView{Text: "unknown", Coverage: fmt.Sprintf("%d/%d measured", measured, eligible), Measured: measured, Eligible: eligible}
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
	Key        string
	KeyUnknown bool
	Steps      int
	AvgTime    string
	Cost       metricView
	CostShare  int
	Input      metricView
	Output     metricView
	CacheRead  metricView
	CacheWrite metricView
	Reasoning  metricView
	Duration   string
	cost       *float64
}

func newUsage(key string, u store.Usage) usageView {
	key, unknown := usageKey(key)
	return usageView{
		Key:        key,
		KeyUnknown: unknown,
		Steps:      u.Steps,
		AvgTime:    formatDuration(u.AvgDurationMS),
		Duration:   formatDuration(u.DurationMS),
		Cost:       costMetric(u.CostUSD),
		Input:      countMetric(u.InputTokens),
		Output:     countMetric(u.OutputTokens),
		CacheRead:  countMetric(u.CacheReadTokens),
		CacheWrite: countMetric(u.CacheWriteTokens),
		Reasoning:  countMetric(u.ReasoningTokens),
		cost:       u.CostUSD.Total,
	}
}

type page struct {
	Favicon     template.URL
	Repository  string
	GeneratedAt timeView
	Slots       int
	Busy        int
	SlotCards   []slotView
	WaitingPRs  []waitingView
	Tasks       tasksView
	Releases    releasesView
	Runs        store.RunCounts
	Total       usageView
	Stats       []statView
	AvgStep     statView
	Outcomes    distributionView
	Usage       []usageTab
	UsagePeriod *periodView
	Trend       trendView
	TaskPages   []taskPageView
	Now         nowView
	UpdatedAt   timeView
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
	entries := providerEntries(in)
	p := page{
		Live:        in.live,
		Favicon:     faviconURL,
		Repository:  in.Repository,
		GeneratedAt: newTime(snap.GeneratedAt),
		UpdatedAt:   newTime(lastDataChange(in)),
		Slots:       in.Slots,
		Busy:        len(snap.Active),
		Runs:        snap.Aggregates.Runs,
		Tasks:       newTasks(snap.Tasks, limit),
		Releases:    newReleases(snap.Releases, limit),
		Total:       newUsage("all steps", snap.Aggregates.Usage),
		Health:      snap.Health,
		Usage:       newUsageTabs(snap.Aggregates),
		UsagePeriod: newPeriod(snap.Aggregates.Last7Days),
		Trend:       newTrend(snap),
		SlotCards:   newSlots(withLivePauses(snap, entries), in.Slots),
		WaitingPRs:  newWaitingPRs(snap),
		TaskPages:   newTaskPages(snap.Tasks, limit),
	}
	p.Stats = []statView{
		metricStat("Cost (USD)", p.Total.Cost),
		metricStat("Input tokens", p.Total.Input),
		metricStat("Output tokens", p.Total.Output),
	}
	p.AvgStep = durationStat("Avg step duration", p.Total)
	p.Outcomes = newDistribution(p.Tasks.Counts, p.Tasks.Finished)
	p.Releases.Recent = recentReleases(snap.Releases, snap.GeneratedAt)
	p.Now = newNow(snap, p.SlotCards, entries, in.live)
	addTaskSlots(p.TaskPages, p.SlotCards)
	return p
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
