package dashboard

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"io"
	"path/filepath"
	"sync"
	"time"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

const FileName = store.ReportFileName

const DefaultHistoryLimit = store.DefaultRecentLimit

//go:embed template.html now.html history.html usage.html dashboard.css rail.js tabs.js history.js usage.js copy.js task.js pages.js hublink.js live.js
var pageFiles embed.FS

var pageTemplate = sync.OnceValue(func() *template.Template {
	return template.Must(panel.Templates().ParseFS(pageFiles, "*.html", "*.css", "*.js")).Lookup("template.html")
})

var assetFingerprint = panel.AssetFingerprint(panel.Files, pageFiles)

func Path(repoDir string) string { return filepath.Join(repoDir, FileName) }

type Input struct {
	Repository   string
	Slots        int
	Snapshot     *store.Snapshot
	Providers    []ProviderPause
	HistoryLimit int
	Home         string
	live         bool

	startupAgents *store.ControlAgents
}

func (in Input) agents() *store.ControlAgents {
	if in.Snapshot == nil {
		return in.startupAgents
	}
	return in.Snapshot.Agents
}

func Render(w io.Writer, in Input) error {
	if err := pageTemplate().Execute(w, buildPage(in)); err != nil {
		return fmt.Errorf("render dashboard: %w", err)
	}
	return nil
}

func WriteFile(path string, in Input) error {
	var buf bytes.Buffer
	if err := Render(&buf, in); err != nil {
		return err
	}
	if err := store.WriteSharedFileAtomic(path, buf.Bytes()); err != nil {
		return fmt.Errorf("write dashboard: %w", err)
	}
	return nil
}

func newTimePtr(t *time.Time) panel.Time {
	if t == nil {
		return panel.Time{}
	}
	return panel.NewTime(*t)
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
		v.Text = exactCost(*m.Total)
	}
	return v
}

func countMetric(m store.Metric[int64]) metricView {
	v := coverage(m.Measured, m.Eligible)
	if m.Total != nil {
		v.Text, v.Exact = panel.CompactCount(*m.Total), exactCount(*m.Total)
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
		AvgTime:    spacedDuration(u.AvgDurationMS),
		Duration:   spacedDuration(u.DurationMS),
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
	Agents      *store.ControlAgents
	Favicon     template.URL
	Repository  string
	GeneratedAt panel.Time
	Slots       int
	Busy        int
	Outside     int
	SlotCards   []slotView
	OwnerPRs    *ownerPRsView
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
	Factory     *factoryStateView
	UpdatedAt   panel.Time
	Health      store.TelemetryHealth
	Live        bool
	InstanceID  string
	Version     uint64
	RefreshMS   int64
	Assets      string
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
		Agents:      in.agents(),
		Live:        in.live,
		Favicon:     panel.FaviconURL,
		Repository:  in.Repository,
		GeneratedAt: panel.NewTime(snap.GeneratedAt),
		UpdatedAt:   panel.NewTime(lastDataChange(in)),
		Slots:       in.Slots,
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
		TaskPages:   newTaskPages(snap.Tasks, in.Repository, limit),
	}
	p.OwnerPRs = newOwnerPRs(snap, in.Repository, p.SlotCards)
	p.Busy, p.Outside = countBusy(p.SlotCards)
	p.Stats = []statView{
		metricStat("Cost (USD)", p.Total.Cost),
		metricStat("Input tokens", p.Total.Input),
		metricStat("Output tokens", p.Total.Output),
	}
	p.AvgStep = durationStat("Avg step duration", p.Total)
	p.Outcomes = newDistribution(p.Tasks.Counts, p.Tasks.Finished)
	p.Releases.Recent = recentReleases(snap.Releases, snap.GeneratedAt)
	p.Now = newNow(snap, p.SlotCards, entries, p.OwnerPRs, in.live)
	p.Factory = newFactoryState(snap, p.SlotCards)
	addTaskSlots(p.TaskPages, p.SlotCards)
	addTaskWaits(p.TaskPages, p.WaitingPRs)
	shortenLogs(p.TaskPages, in.Home)
	return p
}
