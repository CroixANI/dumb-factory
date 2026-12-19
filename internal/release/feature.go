package release

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"

	"dumb-factory/internal/github"
)

// closeCompletedFeatures closes open type:feature issues whose discovered
// child tasks are all CLOSED. Features without any child task are skipped.
func (m *Reconciler) closeCompletedFeatures(ctx context.Context) IdleResult {
	logger := m.log()
	issues, err := m.ops.listAllIssues(ctx)
	if ctx.Err() != nil {
		return IdleResult{}
	}
	if err != nil {
		logger.Error("lifecycle: issue listing failed; skipping feature closure", "err", err)
		return IdleResult{Failed: true}
	}
	byNumber := make(map[int]github.Issue, len(issues))
	for _, iss := range issues {
		byNumber[iss.Number] = iss
	}

	var result IdleResult
	for _, feature := range issues {
		if ctx.Err() != nil {
			return result
		}
		if !isOpen(feature) || !feature.HasLabel(featureLabel) {
			continue
		}
		var native []github.RelatedIssue
		if m.ops.subIssues != nil {
			s, serr := m.ops.subIssues(ctx, feature.Number)
			if ctx.Err() != nil {
				return result
			}
			switch {
			case errors.Is(serr, github.ErrUnsupported):
				logger.Debug("lifecycle: native sub-issues unsupported; using textual children",
					"feature", feature.Number, "err", serr)
			case serr != nil:
				logger.Warn("lifecycle: sub-issue data incomplete; keeping feature open",
					"feature", feature.Number, "err", serr)
				result.Failed = true
				continue
			default:
				native = s
			}
		}
		closure := evaluateFeatureClosure(feature, issues, byNumber, native, m.owner, m.repo)
		if len(closure.children) == 0 {
			switch {
			case len(closure.foreignOpen) > 0:
				logger.Info("lifecycle: feature has sub-issues in other repositories without confirmed closure",
					"feature", feature.Number, "open_children", closure.foreignOpen)
			case len(closure.localOpen) > 0:
				logger.Info("lifecycle: feature has local child tasks without confirmed closure",
					"feature", feature.Number, "open_children", closure.localOpen)
			default:
				logger.Info("lifecycle: feature has no child tasks; skipping", "feature", feature.Number)
			}
			continue
		}
		children := closure.children
		comment := featureCloseComment(children)
		if ctx.Err() != nil {
			return result
		}
		if err := m.ops.closeIssue(ctx, feature.Number, comment); err != nil {
			if ctx.Err() != nil {
				return result
			}
			logger.Error("lifecycle: failed to close feature", "feature", feature.Number, "err", err)
			result.Failed = true
			continue
		}
		logger.Info("lifecycle: closed completed feature", "feature", feature.Number, "children", children)
		result.Changed = true
	}
	return result
}

type featureClosure struct {
	children    []string // child references to report when closure is allowed
	localOpen   []int
	foreignOpen []string
}

func evaluateFeatureClosure(feature github.Issue, issues []github.Issue, byNumber map[int]github.Issue, native []github.RelatedIssue, owner, repo string) featureClosure {
	var local []int
	localBlocked := make(map[int]bool)
	foreignBlocked := make(map[string]bool)
	for _, sub := range native {
		closed := strings.EqualFold(sub.State, "CLOSED")
		if sub.InRepo(owner, repo) {
			local = append(local, sub.Number)
			localBlocked[sub.Number] = localBlocked[sub.Number] || !closed
		} else {
			ref := strings.ToLower(sub.Ref(owner, repo))
			foreignBlocked[ref] = foreignBlocked[ref] || !closed
		}
	}
	var foreignRefs, foreignOpen []string
	for ref, blocked := range foreignBlocked {
		if blocked {
			foreignOpen = append(foreignOpen, ref)
		}
		foreignRefs = append(foreignRefs, ref)
	}
	if len(foreignOpen) > 0 {
		sort.Strings(foreignOpen)
		return featureClosure{foreignOpen: foreignOpen}
	}

	localChildren := github.ExtractFeatureChildTasks(feature, issues, local)
	var localOpen []int
	for _, n := range localChildren {
		if localBlocked[n] || !strings.EqualFold(byNumber[n].State, "CLOSED") {
			localOpen = append(localOpen, n)
		}
	}
	if len(localOpen) > 0 {
		return featureClosure{localOpen: localOpen}
	}
	sort.Strings(foreignRefs)
	children := make([]string, 0, len(localChildren)+len(foreignRefs))
	for _, n := range localChildren {
		children = append(children, "#"+strconv.Itoa(n))
	}
	return featureClosure{children: append(children, foreignRefs...)}
}

// featureCloseComment builds the summary comment posted on a closed Feature.
func featureCloseComment(children []string) string {
	return "All child tasks of this Feature are closed:\n\n" +
		"- " + strings.Join(children, "\n- ") +
		"\n\nClosed automatically by dumb-factory."
}

// isOpen reports whether issue state is OPEN.
func isOpen(iss github.Issue) bool {
	return strings.EqualFold(iss.State, "OPEN")
}
