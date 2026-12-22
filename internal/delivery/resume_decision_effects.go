package delivery

import (
	"dumb-factory/internal/git"
	"dumb-factory/internal/store"
)

func unsentPreservedFix(rec store.ReviewRecord) bool {
	return rec.Phase == store.ReviewPhasePush && rec.PreservedFixRef == preservedRefPrefix+"resume-fix-"+rec.FixSHA &&
		len(rec.Effects) > 0 && rec.Effects[len(rec.Effects)-1] == (store.ReviewEffect{
		Key: pushKey(rec.HeadSHA, rec.FixSHA), Kind: store.ReviewEffectPush, State: store.ReviewEffectAbsent,
		Round: rec.Round, HeadSHA: rec.HeadSHA, Target: rec.FixSHA,
	})
}

type resumeHop struct {
	key, from, to string
	fix           bool
	state         store.ReviewEffectState
}

func recordHops(rec store.ReviewRecord, head string) (moved, later []resumeHop, err error) {
	var hops []resumeHop
	nodes := []string{rec.HeadSHA}
	for _, e := range rec.Effects {
		if e.Kind != store.ReviewEffectPush {
			continue
		}
		h := resumeHop{key: e.Key, from: e.HeadSHA, to: e.Target, fix: e.Key == pushKey(e.HeadSHA, e.Target), state: e.State}
		if !h.fix && e.Key != repairKey(e.HeadSHA, e.Target) || !git.IsCommitID(h.to) || h.to == h.from ||
			len(hops) > 0 && h.from != hops[len(hops)-1].to {
			return nil, nil, resumeRefuse(ResumeRefusedRecord, "the recorded pushes do not form one chain of commits")
		}
		if len(hops) == 0 {
			nodes = []string{h.from}
		}
		for _, n := range nodes {
			if n == h.to {
				return nil, nil, resumeRefuse(ResumeRefusedRecord, "the recorded pushes do not form one chain of commits")
			}
		}
		nodes = append(nodes, h.to)
		hops = append(hops, h)
	}
	at, expected := -1, -1
	for i, n := range nodes {
		if n == head {
			at = i
		}
		if n == rec.HeadSHA {
			expected = i
		}
	}
	switch {
	case expected < 0:
		return nil, nil, resumeRefuse(ResumeRefusedRecord, "the recorded pushes do not lead to the head the record expects")
	case at < 0:
		return nil, nil, resumeRefuse(ResumeRefusedForeign, "the remote head is not a commit the record explains")
	case at < expected:
		return nil, nil, resumeRefuse(ResumeRefusedForeign, "the remote head is behind the head the record expects")
	}
	for i, h := range hops[:at] {
		readback := h.state == store.ReviewEffectPending ||
			h.fix && h.to == rec.FixSHA && unsentPreservedFix(rec)
		if h.state != store.ReviewEffectConfirmed && (i != at-1 || !readback) {
			return nil, nil, resumeRefuse(ResumeRefusedUnsettled, "a recorded push before the remote head is not confirmed")
		}
	}
	for _, h := range hops[at:] {
		if h.state == store.ReviewEffectConfirmed {
			return nil, nil, resumeRefuse(ResumeRefusedForeign, "a confirmed push of the record is not on the remote")
		}
	}
	if len(hops[at:]) > 1 {
		return nil, nil, resumeRefuse(ResumeRefusedUnsettled, "several recorded pushes are not on the remote head")
	}
	return hops[expected:at], hops[at:], nil
}

func hasEffect(rec store.ReviewRecord, key string) bool {
	for _, e := range rec.Effects {
		if e.Key == key {
			return true
		}
	}
	return false
}

func pendingProblem(rec store.ReviewRecord, reviewKey string) error {
	for _, e := range rec.Effects {
		switch {
		case e.State != store.ReviewEffectPending, e.Kind == store.ReviewEffectPush:
		case e.Key == reviewKey:
		default:
			return resumeRefuse(ResumeRefusedUnsettled, "a %s write of the record is not settled", e.Kind)
		}
	}
	return nil
}
