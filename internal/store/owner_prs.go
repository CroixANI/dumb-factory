package store

import (
	"cmp"
	"slices"
	"time"
)

const (
	MaxOwnerPRReasonBytes = 256
	ResumeProofMaxAge     = 5 * time.Minute
)

type OwnerPRStatus string

const (
	OwnerPRHumanReview OwnerPRStatus = "human_review_required"
	OwnerPRResume      OwnerPRStatus = "resume_required"
)

type OwnerPR struct {
	Number      int           `json:"number"`
	URL         string        `json:"url"`
	Title       string        `json:"title,omitempty"`
	IssueNumber int           `json:"issue_number,omitempty"`
	Status      OwnerPRStatus `json:"status"`
	Reason      string        `json:"reason,omitempty"`
	HoldLabels  []string      `json:"hold_labels,omitempty"`
	Resumable   bool          `json:"resumable,omitempty"`
	Approved    bool          `json:"approved,omitempty"`
	CheckedAt   *time.Time    `json:"checked_at,omitempty"`
	Evidence    string        `json:"evidence,omitempty"`
}

func (p OwnerPR) Held() bool { return len(p.HoldLabels) > 0 }

func (p OwnerPR) proofExpired(now time.Time) bool {
	if p.CheckedAt == nil {
		return p.Resumable
	}
	age := now.Sub(*p.CheckedAt)
	return age < 0 || age >= ResumeProofMaxAge
}

func (p *OwnerPR) dropProof() {
	p.Resumable, p.CheckedAt = false, nil
	if p.Status == OwnerPRResume {
		p.Status = OwnerPRHumanReview
	}
}

type OwnerPRs struct {
	ObservedAt *time.Time `json:"observed_at,omitempty"`
	FailedAt   *time.Time `json:"failed_at,omitempty"`
	PRs        []OwnerPR  `json:"prs"`
}

func (o *OwnerPRs) Clone() *OwnerPRs {
	if o == nil {
		return nil
	}
	out := &OwnerPRs{ObservedAt: utcPtr(o.ObservedAt), FailedAt: utcPtr(o.FailedAt), PRs: make([]OwnerPR, len(o.PRs))}
	for i, pr := range o.PRs {
		pr.HoldLabels, pr.CheckedAt = slices.Clone(pr.HoldLabels), utcPtr(pr.CheckedAt)
		out.PRs[i] = pr
	}
	return out
}

func (o *OwnerPRs) Includes(prURL string) bool {
	return o != nil && prURL != "" && slices.ContainsFunc(o.PRs, func(pr OwnerPR) bool { return SamePR(pr.URL, prURL) })
}

func (o *OwnerPRs) proofExpired(now time.Time) bool {
	return o != nil && slices.ContainsFunc(o.PRs, func(pr OwnerPR) bool { return pr.proofExpired(now) })
}

func (o *OwnerPRs) newerThan(at time.Time) bool {
	return o != nil && (o.ObservedAt != nil && o.ObservedAt.After(at) || o.FailedAt != nil && o.FailedAt.After(at))
}

type ownerPRsUpdate struct {
	at     time.Time
	failed bool
	prs    []OwnerPR
}

func (w *Writer) RecordOwnerPRs(at time.Time, prs []OwnerPR) bool {
	list := (&OwnerPRs{PRs: prs}).Clone().PRs
	for i := range list {
		list[i].Title = boundIssueTitle(list[i].Title)
		list[i].Reason = truncateUTF8(list[i].Reason, MaxOwnerPRReasonBytes)
	}
	slices.SortStableFunc(list, func(a, b OwnerPR) int { return cmp.Compare(a.Number, b.Number) })
	return w.sendUpdate(update{ownerPRs: &ownerPRsUpdate{at: at.UTC(), prs: list}})
}

func (w *Writer) RecordOwnerPRsFailure(at time.Time) bool {
	return w.sendUpdate(update{ownerPRs: &ownerPRsUpdate{at: at.UTC(), failed: true}})
}

func (w *Writer) applyOwnerPRs(u ownerPRsUpdate) {
	if w.ownerPRs.newerThan(u.at) {
		return
	}
	next := &OwnerPRs{ObservedAt: &u.at, PRs: u.prs}
	if u.failed {
		if next = w.ownerPRs.Clone(); next == nil {
			next = &OwnerPRs{}
		}
		next.FailedAt = &u.at
	}
	if !sameOwnerPRs(w.ownerPRs, next) {
		w.changed, w.stateDirty = true, true
	}
	w.ownerPRs = next
}

func sameOwnerPRs(a, b *OwnerPRs) bool {
	return a != nil && b != nil && (a.FailedAt == nil) == (b.FailedAt == nil) && slices.EqualFunc(a.PRs, b.PRs, func(x, y OwnerPR) bool {
		return x.Number == y.Number && x.URL == y.URL && x.Title == y.Title && x.IssueNumber == y.IssueNumber &&
			x.Status == y.Status && x.Reason == y.Reason && x.Resumable == y.Resumable && x.Approved == y.Approved && x.Evidence == y.Evidence && slices.Equal(x.HoldLabels, y.HoldLabels)
	})
}

func projectOwnerPRs(observed *OwnerPRs, runs map[string]*runState, now time.Time) *OwnerPRs {
	out := observed.Clone()
	if out == nil || len(out.PRs) == 0 {
		return out
	}
	byPR := map[string][]*RunSummary{}
	for _, pr := range out.PRs {
		byPR[canonicalPRURL(pr.URL)] = nil
	}
	for _, rs := range runs {
		key := canonicalPRURL(rs.sum.PRURL)
		if _, listed := byPR[key]; listed {
			byPR[key] = append(byPR[key], &rs.sum)
		}
	}
	var at time.Time
	if out.ObservedAt != nil {
		at = *out.ObservedAt
	}
	out.PRs = slices.DeleteFunc(out.PRs, func(pr OwnerPR) bool {
		return slices.ContainsFunc(byPR[canonicalPRURL(pr.URL)], func(r *RunSummary) bool { return pr.handledBy(r, at) })
	})
	for i := range out.PRs {
		pr := &out.PRs[i]
		if slices.ContainsFunc(byPR[canonicalPRURL(pr.URL)], func(r *RunSummary) bool { return r.Status == StatusRunning }) {
			pr.dropProof()
			pr.Evidence = ""
		} else if pr.proofExpired(now) {
			pr.dropProof()
		}
	}
	return out
}

func (s *Snapshot) Working(prURL string) bool {
	works := func(r RunSummary) bool { return SamePR(r.PRURL, prURL) }
	return slices.ContainsFunc(s.Active, works) || slices.ContainsFunc(s.Waiting, works)
}

func (p OwnerPR) handledBy(r *RunSummary, observedAt time.Time) bool {
	switch {
	case r.Status == StatusRunning:
		since, holdable := r.holdableSince()
		return !p.Held() || !holdable || !observedAt.After(since)
	case r.Delivery != nil && r.Delivery.Kind == DeliveryMerged && SamePR(r.Delivery.PRURL, p.URL):
		return true
	case r.PRClosure != nil && r.PRClosure.At.After(observedAt) && SamePR(r.PRClosure.PRURL, p.URL):
		return true
	default:
		return r.Status == StatusSucceeded && r.FinishedAt != nil && r.FinishedAt.After(observedAt)
	}
}

func (r *RunSummary) holdableSince() (time.Time, bool) {
	if n := len(r.SlotTransitions); n > 0 {
		return r.SlotTransitions[n-1].Time, true
	}
	if r.Kind != KindResume {
		return r.StartedAt, true
	}
	for i := len(r.StageTransitions) - 1; i >= 0; i-- {
		if r.StageTransitions[i].Stage == StageWaitingMerge {
			return r.StageTransitions[i].Time, true
		}
	}
	return time.Time{}, false
}
