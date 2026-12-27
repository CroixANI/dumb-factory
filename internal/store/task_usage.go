package store

import (
	"strconv"
	"strings"
	"time"
)

type PRStatus string

const (
	PRMerged     PRStatus = "merged"
	PRClosed     PRStatus = "closed"
	PRUnresolved PRStatus = "unresolved"
)

type Durations struct {
	WorkerMS      int64 `json:"worker_ms"`
	HostMS        int64 `json:"host_ms"`
	QuotaWaitMS   int64 `json:"quota_wait_ms"`
	ReadyWaitMS   int64 `json:"ready_wait_ms"`
	ReadyWaitOpen bool  `json:"ready_wait_open,omitempty"`
}

func (d *Durations) advance(ms int64) {
	if d.ReadyWaitOpen {
		d.ReadyWaitMS += ms
	}
}

type TaskTiming struct {
	ElapsedMS   int64 `json:"elapsed_ms"`
	ElapsedOpen bool  `json:"elapsed_open,omitempty"`
	Durations
}

type PRUsage struct {
	Repository string     `json:"repository,omitempty"`
	Number     int        `json:"number"`
	URL        string     `json:"url"`
	Status     PRStatus   `json:"status"`
	Inferred   bool       `json:"inferred,omitempty"`
	ResolvedAt *time.Time `json:"resolved_at,omitempty"`
	Executions int        `json:"executions"`
	Usage      Usage      `json:"usage"`
	Durations  Durations  `json:"durations"`

	rank int
}

func (p *PRUsage) resolve(status PRStatus, at time.Time, inferred bool) {
	rank := prStatusRank(status, inferred)
	if rank <= p.rank {
		return
	}
	resolved := at.UTC()
	p.rank, p.Status, p.Inferred, p.ResolvedAt = rank, status, inferred, &resolved
}

func prStatusRank(status PRStatus, inferred bool) int {
	switch {
	case status == PRMerged && !inferred:
		return 3
	case status == PRMerged:
		return 2
	case status == PRClosed:
		return 1
	}
	return 0
}

type spendGroup struct {
	usage      Usage
	executions int
	workerMS   int64
	hostMS     int64
	quota      []Interval
	looseQuota int64
	ready      []Interval
}

func (g *spendGroup) add(st *Step) {
	g.executions++
	g.usage.add(st)
	if st.WorkerID == WorkerHost {
		g.hostMS += max(st.DurationMS, 0)
	} else {
		g.workerMS += max(st.DurationMS, 0)
	}
	if st.WaitMS <= 0 {
		return
	}
	if st.StartedAt == nil || st.StartedAt.IsZero() {
		g.looseQuota += st.WaitMS
		return
	}
	g.quota = append(g.quota, Interval{Start: st.StartedAt.Add(-time.Duration(st.WaitMS) * time.Millisecond), End: *st.StartedAt})
}

func (g *spendGroup) durations(cuts []Interval, readyOpen bool) Durations {
	return Durations{
		WorkerMS:      g.workerMS,
		HostMS:        g.hostMS,
		QuotaWaitMS:   UnionDuration(g.quota).Milliseconds() + g.looseQuota,
		ReadyWaitMS:   UnionDuration(subtractIntervals(MergeIntervals(g.ready), cuts)).Milliseconds(),
		ReadyWaitOpen: readyOpen,
	}
}

type prGroup struct {
	spendGroup
	pr        PRUsage
	readyOpen bool
}

type spendLedger struct {
	all          spendGroup
	unattributed spendGroup
	prs          map[string]*prGroup
	order        []string
	cuts         []Interval
	readyOpen    bool
}

func newSpendLedger() *spendLedger {
	return &spendLedger{prs: map[string]*prGroup{}}
}

func (l *spendLedger) pr(id prIdentity) *prGroup {
	g := l.prs[id.key]
	if g == nil {
		g = &prGroup{pr: PRUsage{Repository: id.repository, Number: id.number, URL: id.url, Status: PRUnresolved}}
		l.prs[id.key] = g
		l.order = append(l.order, id.key)
	}
	return g
}

func (l *spendLedger) addRun(r *RunSummary) {
	for _, id := range runPRIdentities(r) {
		l.pr(id)
	}
	l.cuts = append(l.cuts, r.workerIntervals()...)
}

func (l *spendLedger) addStep(r *RunSummary, st *Step) {
	l.all.add(st)
	if id, ok := stepPR(r, st); ok {
		l.pr(id).add(st)
		return
	}
	l.unattributed.add(st)
}

func (l *spendLedger) addReady(r *RunSummary, end time.Time, live bool) {
	waits, open := r.readyWaits(end)
	for _, w := range waits {
		l.all.ready = append(l.all.ready, w.Interval)
		if id, ok := identifyPR(w.pr, r.Repository); ok {
			l.pr(id).ready = append(l.pr(id).ready, w.Interval)
		}
	}
	if !open || !live {
		return
	}
	l.readyOpen = true
	if id, ok := identifyPR(waits[len(waits)-1].pr, r.Repository); ok {
		l.pr(id).readyOpen = true
	}
}

func (l *spendLedger) resolveRun(r *RunSummary) {
	for _, m := range r.DeliveryMilestones {
		id, ok := identifyPR(m.PRURL, r.Repository)
		switch {
		case !ok:
		case m.Kind == MilestoneMerged:
			l.pr(id).pr.resolve(PRMerged, m.Time, false)
		case m.Kind == MilestoneClosed:
			l.pr(id).pr.resolve(PRClosed, m.Time, false)
		}
	}
	if e := r.Delivery; e != nil && e.Kind == DeliveryMerged {
		if id, ok := identifyPR(firstNonEmpty(e.PRURL, r.PRURL), r.Repository); ok {
			l.pr(id).pr.resolve(PRMerged, e.At, false)
		}
	}
	if r.PRClosure.closedPR(r.PRURL) {
		if id, ok := identifyPR(r.PRURL, r.Repository); ok {
			l.pr(id).pr.resolve(PRClosed, r.PRClosure.At, false)
		}
	}
	if !r.Delivery.delivered() && r.deliveredMerge() {
		if id, ok := identifyPR(r.PRURL, r.Repository); ok {
			l.pr(id).pr.resolve(PRMerged, effectiveRunTime(r), true)
		}
	}
}

func (c *CycleOutcome) measure(runs []*RunSummary, l *spendLedger, now time.Time) {
	now = now.UTC()
	for i, r := range runs {
		l.resolveRun(r)
		end, live := c.readyEnd(runs, i, now)
		l.addReady(r, end, live)
	}
	c.Usage = l.all.usage
	c.Unattributed = l.unattributed.usage
	c.PRs = make([]PRUsage, 0, len(l.order))
	for _, key := range l.order {
		g := l.prs[key]
		p := g.pr
		p.Executions, p.Usage = g.executions, g.usage
		p.Durations = g.durations(l.cuts, g.readyOpen)
		c.PRs = append(c.PRs, p)
	}
	c.Timing.Durations = l.all.durations(l.cuts, l.readyOpen)
	end := c.EffectiveAt
	if c.Reason == "" && (c.active() || c.Status == TaskWaiting) {
		end, c.Timing.ElapsedOpen = now, true
	}
	c.Timing.ElapsedMS = max(end.Sub(c.StartedAt).Milliseconds(), 0)
	c.measuredAt = now
}

func (c *CycleOutcome) readyEnd(runs []*RunSummary, i int, now time.Time) (time.Time, bool) {
	r := runs[i]
	if !r.Finished() {
		return now, true
	}
	finished := effectiveRunTime(r)
	switch {
	case i+1 < len(runs):
		return laterOf(finished, runs[i+1].StartedAt.UTC()), false
	case c.Reason != "":
		return laterOf(finished, c.EffectiveAt), false
	case c.Status == TaskWaiting:
		return now, true
	}
	return finished, false
}

func (c *CycleOutcome) advance(now time.Time) {
	ms := now.Sub(c.measuredAt).Milliseconds()
	if c.measuredAt.IsZero() || ms <= 0 {
		return
	}
	c.measuredAt = now
	if c.Timing.ElapsedOpen {
		c.Timing.ElapsedMS += ms
	}
	c.Timing.advance(ms)
	for i := range c.PRs {
		c.PRs[i].Durations.advance(ms)
	}
}

func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

type prIdentity struct {
	key        string
	repository string
	number     int
	url        string
}

func identifyPR(raw, fallbackRepo string) (prIdentity, bool) {
	url := canonicalPRURL(raw)
	number := PRNumber(url)
	if number == 0 {
		return prIdentity{}, false
	}
	head, _, _ := strings.Cut(url, prPathMarker)
	repository := repositoryFromURL(head)
	if repository == "" {
		repository = normalizedRepo(fallbackRepo)
	}
	return prIdentity{key: repository + "#" + strconv.Itoa(number), repository: repository, number: number, url: trimmedPRURL(raw)}, true
}

func repositoryFromURL(head string) string {
	if _, rest, ok := strings.Cut(head, "://"); ok {
		head = rest
	}
	parts := strings.Split(head, "/")
	if len(parts) < 3 || parts[len(parts)-2] == "" || parts[len(parts)-1] == "" {
		return ""
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1]
}

func runPRIdentities(r *RunSummary) []prIdentity {
	var out []prIdentity
	seen := map[string]bool{}
	note := func(raw string) {
		if id, ok := identifyPR(raw, r.Repository); ok && !seen[id.key] {
			seen[id.key] = true
			out = append(out, id)
		}
	}
	for _, m := range r.DeliveryMilestones {
		note(m.PRURL)
	}
	note(r.PRURL)
	return out
}

func stepPR(r *RunSummary, st *Step) (prIdentity, bool) {
	prs := runPRIdentities(r)
	switch len(prs) {
	case 0:
		return prIdentity{}, false
	case 1:
		return prs[0], true
	}
	start := stepStart(st)
	if start.IsZero() {
		return prIdentity{}, false
	}
	var current prIdentity
	found := false
	for _, m := range r.DeliveryMilestones {
		if terminalMilestone(m.Kind) || m.Time.After(start) {
			continue
		}
		if id, ok := identifyPR(m.PRURL, r.Repository); ok {
			current, found = id, true
		}
	}
	return current, found
}

func stepStart(st *Step) time.Time {
	switch {
	case st.StartedAt != nil && !st.StartedAt.IsZero():
		return st.StartedAt.UTC()
	case st.FinishedAt != nil && !st.FinishedAt.IsZero():
		return st.FinishedAt.UTC()
	}
	return time.Time{}
}

func executionKey(runID string, index int, st *Step) string {
	if st.ExecutionID != "" {
		return st.ExecutionID
	}
	return executionID(runID, index, *st)
}
