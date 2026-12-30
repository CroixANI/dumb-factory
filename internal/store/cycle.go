package store

import (
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	SummaryMerged        = "merged"
	SummaryArchiveMerged = "archive PR merged"
)

const (
	StageIDConflictRepair = "conflict-repair"
	StageIDMergeWait      = "merge-wait"
	StageIDSetup          = "setup"
	StageIDCheck          = "check"
	StageIDCheckRepair    = "check-repair"
)

const (
	cycleIDPrefix              = "cycle-"
	archiveBranchPrefix        = "spec/archive-milestone-"
	featureArchiveBranchPrefix = "spec/archive-feature-"
)

type cycleTarget struct {
	repo    string
	kind    string
	feature bool
	number  int
}

type cycleEvidence struct {
	target   cycleTarget
	explicit bool
	pr       string
	title    string
	changes  string
}

type cycleInfo struct {
	id       string
	target   cycleTarget
	title    string
	changes  string
	prs      map[string]bool
	closed   bool
	isolated bool
	runs     int
	touched  int
	last     runOutcome
}

type runOutcome struct {
	run    string
	status Status
	cause  string
	stage  Stage
}

type cycleIndex struct {
	repo   string
	cycles map[string]*cycleInfo
	byRun  map[string]string
	clock  int
}

func newCycleIndex(repo string, runs []RunSummary) *cycleIndex {
	idx := &cycleIndex{repo: normalizedRepo(repo), cycles: map[string]*cycleInfo{}, byRun: map[string]string{}}
	ordered := slices.Clone(runs)
	sort.SliceStable(ordered, func(i, j int) bool {
		if !ordered[i].StartedAt.Equal(ordered[j].StartedAt) {
			return ordered[i].StartedAt.Before(ordered[j].StartedAt)
		}
		return ordered[i].RunID < ordered[j].RunID
	})
	for i := range ordered {
		r := &ordered[i]
		if r.CycleID != "" {
			idx.adopt(r)
			continue
		}
		if r.Finished() {
			if c := idx.resolve(r); c != nil {
				idx.byRun[r.RunID] = c.id
			}
		}
	}
	return idx
}

func (idx *cycleIndex) cycleOf(runID string) string {
	return idx.byRun[runID]
}

func (idx *cycleIndex) identify(r *RunSummary) {
	if r.CycleID != "" {
		idx.adopt(r)
		return
	}
	c := idx.resolve(r)
	if c == nil {
		return
	}
	r.CycleID = c.id
	if r.RunSequence <= 0 {
		r.RunSequence = c.runs
	}
	idx.byRun[r.RunID] = c.id
}

func (idx *cycleIndex) adopt(r *RunSummary) {
	c := idx.cycles[r.CycleID]
	if c == nil {
		c = &cycleInfo{id: r.CycleID, prs: map[string]bool{}}
		idx.cycles[c.id] = c
	}
	if _, known := idx.byRun[r.RunID]; !known {
		idx.byRun[r.RunID] = c.id
		c.runs = max(c.runs+1, r.RunSequence)
		if r.RunSequence <= 0 {
			r.RunSequence = c.runs
		}
		idx.touch(c)
		c.attributeRetry(r)
	}
	idx.observe(c, r, idx.evidence(r))
}

func (idx *cycleIndex) resolve(r *RunSummary) *cycleInfo {
	ev := idx.evidence(r)
	if !ev.resolvable() {
		if !r.Finished() || ev.target.kind == "" {
			return nil
		}
		return idx.open(r, ev, true)
	}
	c, isolate := idx.match(ev)
	if c == nil && !isolate && ev.target.number == 0 && ev.pr != "" && !r.Finished() {
		return nil
	}
	if c == nil {
		return idx.open(r, ev, isolate)
	}
	c.runs++
	idx.touch(c)
	c.attributeRetry(r)
	idx.observe(c, r, ev)
	return c
}

func (idx *cycleIndex) match(ev cycleEvidence) (*cycleInfo, bool) {
	if ev.pr != "" {
		var bound []*cycleInfo
		for _, c := range idx.sorted() {
			if c.target.repo == ev.target.repo && c.prs[ev.pr] {
				bound = append(bound, c)
			}
		}
		switch {
		case len(bound) == 1 && bound[0].compatible(ev):
			return bound[0], false
		case len(bound) > 0:
			return nil, true
		}
	}
	if ev.target.number > 0 {
		candidates := idx.candidates(func(c *cycleInfo) bool {
			return c.target == ev.target && c.acceptsPR(ev)
		})
		switch {
		case len(candidates) == 1, len(candidates) > 1 && ev.explicit:
			return candidates[len(candidates)-1], false
		case len(candidates) > 1:
			return nil, true
		}
	}
	if ev.target.kind != KindArchive || ev.target.feature || ev.title == "" || ev.changes == "" {
		return nil, false
	}
	candidates := idx.candidates(func(c *cycleInfo) bool {
		return c.target.repo == ev.target.repo && c.target.kind == KindArchive && !c.target.feature && c.target.number == 0 &&
			c.title == ev.title && c.changes == ev.changes && c.acceptsPR(ev)
	})
	switch len(candidates) {
	case 0:
		return nil, false
	case 1:
		return candidates[0], false
	}
	return nil, true
}

func (idx *cycleIndex) candidates(keep func(*cycleInfo) bool) []*cycleInfo {
	var out []*cycleInfo
	for _, c := range idx.sorted() {
		if !c.closed && !c.isolated && keep(c) {
			out = append(out, c)
		}
	}
	return out
}

func (idx *cycleIndex) sorted() []*cycleInfo {
	out := make([]*cycleInfo, 0, len(idx.cycles))
	for _, c := range idx.cycles {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].touched != out[j].touched {
			return out[i].touched < out[j].touched
		}
		return out[i].id < out[j].id
	})
	return out
}

func (idx *cycleIndex) open(r *RunSummary, ev cycleEvidence, isolated bool) *cycleInfo {
	c := &cycleInfo{id: cycleIDPrefix + r.RunID, prs: map[string]bool{}, isolated: isolated, runs: 1}
	for idx.cycles[c.id] != nil {
		c.id += "-" + strconv.Itoa(len(idx.cycles))
	}
	idx.cycles[c.id] = c
	idx.touch(c)
	idx.observe(c, r, ev)
	return c
}

func (idx *cycleIndex) touch(c *cycleInfo) {
	idx.clock++
	c.touched = idx.clock
}

func (idx *cycleIndex) observe(c *cycleInfo, r *RunSummary, ev cycleEvidence) {
	if c.target.repo == "" {
		c.target.repo = ev.target.repo
	}
	if c.target.kind == "" {
		c.target.kind = ev.target.kind
	}
	if c.target.number == 0 && ev.target.number > 0 && c.target.kind == ev.target.kind {
		c.target.number, c.target.feature = ev.target.number, ev.target.feature
	}
	if ev.pr != "" {
		c.prs[ev.pr] = true
	}
	if c.title == "" {
		c.title = ev.title
	}
	if ev.changes != "" {
		c.changes = ev.changes
	}
	if r.deliveredMerge() || r.Delivery.delivered() {
		c.closed = true
	}
	if r.Finished() {
		c.last = runOutcome{run: r.RunID, status: r.Status, cause: r.FailureCause, stage: r.FailureStage}
	}
}

func (idx *cycleIndex) delivered(r *RunSummary) {
	id := r.CycleID
	if id == "" {
		id = idx.byRun[r.RunID]
	}
	if c := idx.cycles[id]; c != nil {
		c.closed = true
	}
}

func (c *cycleInfo) attributeRetry(r *RunSummary) {
	prev := c.last
	switch {
	case r.RetryCause != "", prev.run == "", prev.run == r.RunID, prev.status == StatusSucceeded:
	case r.Kind == KindResume:
		r.RetryCause, r.RetryStage = RetryCauseManual, prev.stage
	case prev.cause != "":
		r.RetryCause, r.RetryStage = prev.cause, prev.stage
	default:
		r.RetryCause = RetryCauseUnknown
	}
}

func (c *cycleInfo) compatible(ev cycleEvidence) bool {
	if c.target.kind != "" && ev.target.kind != "" && c.target.kind != ev.target.kind {
		return false
	}
	if c.target.number == 0 || ev.target.number == 0 {
		return true
	}
	return c.target.number == ev.target.number && c.target.feature == ev.target.feature
}

func (c *cycleInfo) acceptsPR(ev cycleEvidence) bool {
	if ev.pr == "" || ev.target.kind != KindArchive || len(c.prs) == 0 {
		return true
	}
	return c.prs[ev.pr]
}

func (ev cycleEvidence) resolvable() bool {
	switch {
	case ev.target.kind == "":
		return false
	case ev.pr != "", ev.target.number > 0:
		return true
	}
	return ev.target.kind == KindArchive && ev.title != "" && ev.changes != ""
}

func (idx *cycleIndex) evidence(r *RunSummary) cycleEvidence {
	ev := cycleEvidence{pr: canonicalPRURL(r.PRURL)}
	ev.target.repo = normalizedRepo(r.Repository)
	if ev.target.repo == "" {
		ev.target.repo = idx.repo
	}
	switch {
	case r.archiveTarget():
		ev.target.kind = KindArchive
		ev.target.number, ev.target.feature, ev.explicit = archiveIdentity(r)
		if !ev.target.feature {
			ev.title = strings.TrimSpace(r.Milestone)
		}
		ev.changes = strings.Join(runArchiveChanges(r), ",")
	case r.Kind == KindIssue || r.Kind == KindResume || r.BlueprintID == BlueprintIssue:
		ev.target.kind = KindIssue
		ev.target.number, ev.explicit = max(r.IssueNumber, 0), r.IssueNumber > 0
	}
	return ev
}

func (r *RunSummary) deliveredMerge() bool {
	if r.Status != StatusSucceeded || r.Stage != StageCompleted {
		return false
	}
	return r.Summary == SummaryMerged || r.Summary == SummaryArchiveMerged
}

func runArchiveChanges(r *RunSummary) []string {
	if len(r.ArchiveChanges) > 0 {
		return canonicalChanges(r.ArchiveChanges)
	}
	return canonicalChanges(strings.Split(r.ArchiveChange, ","))
}

func canonicalChanges(changes []string) []string {
	var out []string
	for _, name := range changes {
		if name = strings.TrimSpace(name); name != "" {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func trimmedPRURL(raw string) string {
	u := strings.TrimSpace(raw)
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	return strings.TrimRight(u, "/")
}

func canonicalPRURL(raw string) string {
	return strings.ToLower(trimmedPRURL(raw))
}

func normalizedRepo(repo string) string {
	return strings.ToLower(strings.TrimSpace(repo))
}

func archiveIdentity(r *RunSummary) (number int, feature, explicit bool) {
	switch {
	case r.FeatureNumber > 0:
		return r.FeatureNumber, true, true
	case r.MilestoneNumber > 0:
		return r.MilestoneNumber, false, true
	}
	if n := parseBranchNumber(r.Branch, archiveBranchPrefix); n > 0 {
		return n, false, false
	}
	if n := parseBranchNumber(r.Branch, featureArchiveBranchPrefix); n > 0 {
		return n, true, false
	}
	return 0, false, false
}

func parseBranchNumber(branch, prefix string) int {
	suffix, ok := strings.CutPrefix(strings.TrimSpace(branch), prefix)
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(suffix)
	if err != nil || n <= 0 || strconv.Itoa(n) != suffix {
		return 0
	}
	return n
}

func assignStepIdentities(r *RunSummary) {
	entries := map[string]int{}
	previous := ""
	for i := range r.Steps {
		s := &r.Steps[i]
		if s.StageID != previous {
			entries[s.StageID]++
			previous = s.StageID
		}
		if s.ExecutionID == "" {
			s.ExecutionID = executionID(r.RunID, i, *s)
		}
		if s.OccurrenceID == "" && r.CycleID != "" && s.StageID != "" {
			s.OccurrenceID = occurrenceID(r, *s, entries[s.StageID])
		}
	}
}

func executionID(runID string, index int, s Step) string {
	if s.StageID == "" || s.Attempt <= 0 {
		return runID + "/step-" + strconv.Itoa(index+1)
	}
	return runID + "/" + s.StageID + "/" + strconv.Itoa(s.Attempt)
}

func occurrenceID(r *RunSummary, s Step, entry int) string {
	switch s.StageID {
	case StageIDConflictRepair, StageIDMergeWait, StageIDSetup, StageIDCheck, StageIDCheckRepair:
		return r.CycleID + "/" + s.StageID + "/" + r.RunID + "/" + strconv.Itoa(entry)
	}
	return r.CycleID + "/" + s.StageID + "/round-" + strconv.Itoa(s.Round)
}

func stepIdentityFor(r *RunSummary, s *Step) {
	if s == nil {
		return
	}
	for i := len(r.Steps) - 1; i >= 0; i-- {
		got := r.Steps[i]
		if got.StageID == s.StageID && got.Attempt == s.Attempt && got.Round == s.Round {
			if s.ExecutionID == "" {
				s.ExecutionID = got.ExecutionID
			}
			if s.OccurrenceID == "" {
				s.OccurrenceID = got.OccurrenceID
			}
			if s.RetryCause == "" {
				s.RetryCause = got.RetryCause
			}
			return
		}
	}
}
