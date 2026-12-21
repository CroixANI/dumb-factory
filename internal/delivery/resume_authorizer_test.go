package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// These tests run the evidence authorizer on the real GitHub client against a
// fake gh and on the real record store in a temporary directory. Only gh is
// faked: its responses follow the GraphQL shapes the adapters decode.

var closingIDsRe = regexp.MustCompile(`nodes\(ids: \[(.*?)\]\)`)

// authGH is a fake gh serving one pull request. Its state changes while the
// authorizer reads through hook (called before the nth call of a kind) and
// fail (an error for that call).
type authGH struct {
	t  *testing.T
	mu sync.Mutex

	pr                 int
	head, base, branch string
	issue              int
	refs               []int
	contenders         []int
	issueState         string
	state              string
	draft              bool
	mergeable          string
	labels             []string
	viewer             github.PRActor
	author             github.PRActor
	comments           []github.PRComment
	events             []github.PRLabelEvent
	reviewRequests     []github.PRReviewer
	promotionEvents    []github.PRPromotionEvent
	partialPromotion   bool
	// hidden comments are served by the history but come back null from the
	// closing read (a deleted comment); badType ones come back as another type.
	hidden, badType map[string]bool

	calls map[string]int
	hook  func(kind string, n int)
	fail  func(kind string, n int) error
}

// newAuthGH serves the evidence of in.
func newAuthGH(t *testing.T, in ResumeInput) *authGH {
	t.Helper()
	ev, cl := in.Candidate.Evidence, in.Candidate.Claim
	return &authGH{
		t: t, pr: ev.Number, head: ev.HeadSHA, base: ev.BaseSHA, branch: ev.HeadRef, issue: cl.IssueNumber, refs: []int{cl.IssueNumber},
		issueState: "OPEN", state: ev.State, draft: ev.Draft, mergeable: ev.Mergeable, labels: append([]string(nil), ev.Labels...),
		viewer: ev.Viewer, author: ev.Author, comments: in.History.Comments, events: in.History.LabelEvents,
		calls: map[string]int{},
	}
}

func (g *authGH) set(f func(*authGH)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f(g)
}

func (g *authGH) count(kind string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls[kind]
}

func (g *authGH) client() *github.Client { return github.NewClient(g.run) }

func actorJSON(a github.PRActor) map[string]any {
	return map[string]any{"__typename": a.Type, "login": a.Login}
}

func (g *authGH) run(_ context.Context, args ...string) (string, error) {
	kind := ""
	query, number := "", ""
	for _, a := range args {
		if q, ok := strings.CutPrefix(a, "query="); ok {
			query = q
		}
		if n, ok := strings.CutPrefix(a, "number="); ok {
			number = n
		}
	}
	flat := strings.Join(strings.Fields(query), "")
	switch {
	case len(args) > 1 && args[0] == "issue" && args[1] == "view":
		kind = "issue"
	case strings.Contains(query, "promotionEvents:"):
		kind = "promotion-closing"
	case strings.Contains(query, "comments(last: 1)"):
		kind = "closing"
	case strings.Contains(query, "latestOpinionatedReviews"):
		kind = "eligibility"
	case strings.Contains(query, "pullRequests(states: OPEN"):
		kind = "claim"
	case strings.Contains(query, "issue(number: $number)"):
		kind = "claim-issue"
	case strings.Contains(flat, "comments(first:100"):
		kind = "history"
	case strings.Contains(flat, "timelineItems(itemTypes:[LABELED_EVENT,UNLABELED_EVENT],first:100"):
		kind = "history-labels"
	case strings.Contains(flat, "comments(first:1)"):
		kind = "history-final"
	default:
		g.t.Fatalf("unrecognized gh call: %v", args)
	}
	g.mu.Lock()
	g.calls[kind]++
	n, hook, fail := g.calls[kind], g.hook, g.fail
	g.mu.Unlock()
	if hook != nil {
		hook(kind, n)
	}
	if fail != nil {
		if err := fail(kind, n); err != nil {
			return "", err
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	url := fmt.Sprintf("https://github.com/o/r/pull/%d", g.pr)
	conn := func(nodes ...any) map[string]any {
		if nodes == nil {
			nodes = []any{}
		}
		return map[string]any{"totalCount": len(nodes), "pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}, "nodes": nodes}
	}
	var resp any
	switch kind {
	case "issue":
		resp = map[string]any{"number": g.issue, "title": "Do X", "body": "issue body", "state": g.issueState, "labels": []any{}, "milestone": nil}
	case "eligibility", "closing", "promotion-closing":
		var labels []any
		for _, l := range g.labels {
			labels = append(labels, map[string]any{"name": l})
		}
		var requests []any
		for _, reviewer := range g.reviewRequests {
			requests = append(requests, map[string]any{"requestedReviewer": map[string]any{
				"__typename": reviewer.Type, "login": reviewer.Name, "slug": reviewer.Name,
			}})
		}
		pr := map[string]any{
			"number": g.pr, "url": url, "state": g.state, "isDraft": g.draft, "baseRefName": "main", "baseRefOid": g.base,
			"headRefName": g.branch, "headRefOid": g.head, "isCrossRepository": false,
			"headRepository": map[string]any{"nameWithOwner": "o/r"}, "author": actorJSON(g.author),
			"mergeable": g.mergeable, "labels": conn(labels...), "reviewRequests": conn(requests...), "latestOpinionatedReviews": conn(),
		}
		data := map[string]any{"viewer": actorJSON(g.viewer), "repository": map[string]any{"pullRequest": pr}}
		if kind != "eligibility" {
			newest := func(ids ...string) []any {
				if len(ids) == 0 {
					return []any{}
				}
				return []any{map[string]any{"id": ids[len(ids)-1], "__typename": "LabeledEvent"}}
			}
			var commentIDs, eventIDs []string
			for _, c := range g.comments {
				commentIDs = append(commentIDs, c.ID)
			}
			for _, e := range g.events {
				eventIDs = append(eventIDs, e.ID)
			}
			pr["comments"] = map[string]any{"totalCount": len(commentIDs), "nodes": newest(commentIDs...)}
			pr["timelineItems"] = map[string]any{"filteredCount": len(eventIDs), "nodes": newest(eventIDs...)}
			if kind == "promotion-closing" {
				var events []github.PRPromotionEvent
				for _, e := range g.events {
					typ := "LabeledEvent"
					if e.Removed {
						typ = "UnlabeledEvent"
					}
					events = append(events, github.PRPromotionEvent{ID: e.ID, Type: typ, Label: e.Label, Actor: e.Actor, At: e.CreatedAt})
				}
				events = append(events, g.promotionEvents...)
				slices.SortStableFunc(events, func(a, b github.PRPromotionEvent) int { return a.At.Compare(b.At) })
				var nodes []any
				for _, e := range events {
					node := map[string]any{
						"__typename": e.Type, "id": e.ID, "createdAt": e.At.Format(time.RFC3339),
						"actor": actorJSON(e.Actor), "label": map[string]any{"name": e.Label},
					}
					if e.Type == "PullRequestReview" {
						// This review was drafted before the legacy escalation.
						node["createdAt"] = g.comments[0].CreatedAt.Add(-time.Second).Format(time.RFC3339)
						node["submittedAt"], node["state"] = e.At.Format(time.RFC3339), "COMMENTED"
						node["lastEditedAt"] = nil
						if !e.LastEditedAt.IsZero() {
							node["lastEditedAt"] = e.LastEditedAt.Format(time.RFC3339)
						}
					}
					nodes = append(nodes, node)
				}
				timeline := conn(nodes...)
				if g.partialPromotion {
					timeline["totalCount"] = len(nodes) + 1
				}
				pr["promotionEvents"] = timeline
			}
			if m := closingIDsRe.FindStringSubmatch(query); m != nil {
				var versions []any
				for _, quoted := range strings.Split(m[1], ", ") {
					id, err := strconv.Unquote(quoted)
					if err != nil {
						g.t.Fatalf("bad ID in %s", query)
					}
					var node any
					for _, c := range g.comments {
						if c.ID == id && !g.hidden[id] {
							edited := any(nil)
							if c.Edited {
								edited = c.LastEditedAt.Format(time.RFC3339)
							}
							typ := "IssueComment"
							if g.badType[id] {
								typ = "PullRequest"
							}
							node = map[string]any{"__typename": typ, "id": c.ID, "createdAt": c.CreatedAt.Format(time.RFC3339), "lastEditedAt": edited, "author": actorJSON(c.Author)}
						}
					}
					versions = append(versions, node)
				}
				data["nodes"] = versions
			}
		}
		resp = map[string]any{"data": data}
	case "claim":
		refs := func(nums ...int) map[string]any {
			var nodes []any
			for _, r := range nums {
				nodes = append(nodes, map[string]any{"number": r, "repository": map[string]any{"nameWithOwner": "o/r"}})
			}
			return conn(nodes...)
		}
		var nodes []any
		if g.state == "OPEN" {
			nodes = append(nodes, map[string]any{"number": g.pr, "url": url, "body": "", "headRefName": g.branch, "headRefOid": g.head, "closingIssuesReferences": refs(g.refs...)})
		}
		for _, c := range g.contenders {
			nodes = append(nodes, map[string]any{
				"number": c, "url": fmt.Sprintf("https://github.com/o/r/pull/%d", c), "body": "", "headRefName": "other",
				"headRefOid": strings.Repeat("c", 40), "closingIssuesReferences": refs(g.issue),
			})
		}
		resp = map[string]any{"data": map[string]any{"repository": map[string]any{"nameWithOwner": "o/r", "pullRequests": conn(nodes...)}}}
	case "claim-issue":
		num, _ := json.Number(number).Int64()
		resp = map[string]any{"data": map[string]any{"repository": map[string]any{"issue": map[string]any{
			"number": num, "state": g.issueState, "repository": map[string]any{"nameWithOwner": "o/r"},
		}}}}
	default:
		pr := map[string]any{"number": g.pr, "url": url, "headRefOid": g.head, "repository": map[string]any{"nameWithOwner": "o/r"}}
		var comments, events []any
		for _, c := range g.comments {
			edited := any(nil)
			if c.Edited {
				edited = c.LastEditedAt.Format(time.RFC3339)
			}
			comments = append(comments, map[string]any{
				"id": c.ID, "body": c.Body, "createdAt": c.CreatedAt.Format(time.RFC3339), "lastEditedAt": edited, "author": actorJSON(c.Author),
			})
		}
		for _, e := range g.events {
			typ := "LabeledEvent"
			if e.Removed {
				typ = "UnlabeledEvent"
			}
			events = append(events, map[string]any{
				"__typename": typ, "id": e.ID, "createdAt": e.CreatedAt.Format(time.RFC3339), "actor": actorJSON(e.Actor), "label": map[string]any{"name": e.Label},
			})
		}
		switch kind {
		case "history":
			pr["comments"] = conn(comments...)
		case "history-labels":
			timeline := conn(events...)
			delete(timeline, "totalCount")
			timeline["filteredCount"] = len(events)
			pr["timelineItems"] = timeline
		default:
			pr["comments"] = map[string]any{"totalCount": len(comments)}
			pr["timelineItems"] = map[string]any{"filteredCount": len(events)}
		}
		resp = map[string]any{"data": map[string]any{"viewer": map[string]any{"login": g.viewer.Login}, "repository": map[string]any{"pullRequest": pr}}}
	}
	out, err := json.Marshal(resp)
	if err != nil {
		g.t.Fatal(err)
	}
	return string(out), nil
}

// authLegacy is the legacy #116 pull request at head: request changes of round
// 1/3 and the automatic handoff after a failed fix, with no review record.
func authLegacy(head, branch string, issue int) ResumeInput {
	in := legacyResume(commentHandoff(handoffAuto, legacyReviewBody(1, 3, head, runner.VerdictRequestChanges), legacyEscalationStopped(1, 3, legacyFixFailedText)))
	moveHead(&in, head)
	in.Candidate.Evidence.HeadRef, in.Candidate.Claim.HeadRef, in.Candidate.Claim.IssueNumber = branch, branch, issue
	return in
}

func authConfig(maxRounds int) *config.Config {
	return &config.Config{
		Repo: "o/r", Coder: config.AgentConfig{Provider: "claude"},
		Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "codex", Model: "m1"}, MaxRounds: maxRounds},
	}
}

// authEnv is an authorizer on the real adapters.
type authEnv struct {
	t    *testing.T
	gh   *authGH
	cfg  *config.Config
	lock *store.RepoLock
	recs *store.ReviewRecords
	auth *ResumeEvidenceAuthorizer
}

func newAuthEnv(t *testing.T, in ResumeInput) *authEnv {
	t.Helper()
	lock, err := store.AcquireRepoLock(t.TempDir(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Release() })
	recs, err := lock.ReviewRecords()
	if err != nil {
		t.Fatal(err)
	}
	if in.Record.Revision > 0 {
		rec := in.Record
		rec.Revision = 0
		if _, err := recs.Save(rec); err != nil {
			t.Fatalf("save the record: %v", err)
		}
	}
	e := &authEnv{t: t, gh: newAuthGH(t, in), cfg: authConfig(3), lock: lock, recs: recs}
	e.auth, err = NewResumeEvidenceAuthorizer(e.cfg, e.gh.client(), recs, ResumeTarget{Repo: "o/r", PR: in.Candidate.Number, Head: in.Candidate.Head})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func wantAuthRefusal(t *testing.T, err error, code ResumeRefusalCode) {
	t.Helper()
	var r *ResumeRefusal
	if !errors.As(err, &r) || r.Code != code {
		t.Fatalf("err = %v, want a %s refusal", err, code)
	}
}

func wantAuthUnreadable(t *testing.T, err error) {
	t.Helper()
	var r *ResumeRefusal
	if err == nil || errors.As(err, &r) {
		t.Fatalf("err = %v, want an unreadable state that is no refusal", err)
	}
}

func TestEvidenceAuthorizerLegacy116(t *testing.T) {
	in := authLegacy(handoffHead, "feat/issue-3-x", 3)
	e := newAuthEnv(t, in)
	az, err := e.auth.Authorize(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	d := az.Decision
	if d.Action != ResumeActionFix || d.Round != 1 || d.MaxRounds != 3 || d.HeadSHA != handoffHead || !d.Legacy || d.Handoff == nil ||
		d.Review == nil || d.Review.Verdict != runner.VerdictRequestChanges {
		t.Fatalf("decision = %+v", d)
	}
	if az.PRURL != "https://github.com/o/r/pull/116" || az.Branch != "feat/issue-3-x" || az.Issue.Number != 3 || az.Issue.Title != "Do X" || az.Viewer != legacyFactory {
		t.Fatalf("authorization = %+v", az)
	}
	cp := &fakeResumeCheckpoint{}
	step, err := e.auth.StepInput(az, cp)
	if err != nil {
		t.Fatal(err)
	}
	if step.Decision.Action != ResumeActionFix || step.PRURL != az.PRURL || step.Branch != az.Branch || step.Issue.Number != 3 || step.Checkpoint != cp {
		t.Fatalf("step input = %+v", step)
	}
	again, err := step.Authorize(context.Background())
	if err != nil || !sameResumeStep(d, again) {
		t.Fatalf("revalidation = %+v, %v; want the authorized step", again, err)
	}
	// Every decision reads everything fresh: the early head check, the history
	// once, the claim and the closing read.
	if e.gh.count("eligibility") != 2 || e.gh.count("closing") != 2 || e.gh.count("claim") != 2 || e.gh.count("history") != 2 || e.gh.count("issue") != 1 {
		t.Errorf("reads: %v", e.gh.calls)
	}
}

func TestEvidenceAuthorizerRecordBackedSteps(t *testing.T) {
	for name, tc := range map[string]struct {
		in     func(*testing.T) ResumeInput
		action ResumeAction
		round  int
	}{
		"review interrupted":    {atReview, ResumeActionReview, 1},
		"fix after the comment": {atVerdict, ResumeActionFix, 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := newAuthEnv(t, tc.in(t))
			az, err := e.auth.Authorize(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if az.Decision.Action != tc.action || az.Decision.Round != tc.round || az.Decision.Legacy {
				t.Fatalf("decision = %+v", az.Decision)
			}
		})
	}
}

// TestEvidenceAuthorizerNeverFallsBackFromTheRecord pins that a record that
// cannot be used refuses even when the comments alone would prove the legacy
// pair, and that a record that appears or is damaged after the first
// authorization takes the decision away from the comments.
func TestEvidenceAuthorizerNeverFallsBackFromTheRecord(t *testing.T) {
	recordFile := func(e *authEnv) string {
		files, _ := filepath.Glob(filepath.Join(filepath.Dir(e.lock.Path()), store.ReviewRecordsDirName, "*"))
		if len(files) != 1 {
			e.t.Fatalf("record files = %v", files)
		}
		return files[0]
	}
	t.Run("corrupt from the start", func(t *testing.T) {
		in := authLegacy(handoffHead, "feat/issue-3-x", 3)
		e := newAuthEnv(t, atVerdict(t))
		e.gh = newAuthGH(t, in)
		e.auth, _ = NewResumeEvidenceAuthorizer(e.cfg, e.gh.client(), e.recs, ResumeTarget{Repo: "o/r", PR: 116, Head: handoffHead})
		if err := os.WriteFile(recordFile(e), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := e.auth.Authorize(context.Background())
		wantAuthRefusal(t, err, ResumeRefusedRecord)
		if !strings.Contains(err.Error(), "corrupt") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("corrupted after the authorization", func(t *testing.T) {
		in := atVerdict(t)
		e := newAuthEnv(t, in)
		if _, err := e.auth.Authorize(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(recordFile(e), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := e.auth.Revalidate(context.Background())
		wantAuthRefusal(t, err, ResumeRefusedRecord)
	})
	t.Run("foreign repository", func(t *testing.T) {
		e := newAuthEnv(t, atVerdict(t))
		other, err := store.AcquireRepoLock(t.TempDir(), "o", "other")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = other.Release() })
		recs, err := other.ReviewRecords()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := NewResumeEvidenceAuthorizer(e.cfg, e.gh.client(), recs, ResumeTarget{Repo: "o/r", PR: 116, Head: decA}); err == nil {
			t.Fatal("a record store of another repository was accepted")
		}
	})
	t.Run("missing record is not assumed", func(t *testing.T) {
		// A pull request with a hold label and neither record nor legacy pair has
		// no step: the missing record selects the comments, which prove nothing.
		in := authLegacy(handoffHead, "feat/issue-3-x", 3)
		in.History.Comments = in.History.Comments[:1]
		e := newAuthEnv(t, in)
		_, err := e.auth.Authorize(context.Background())
		wantAuthRefusal(t, err, ResumeRefusedHandoff)
	})
}

// TestEvidenceAuthorizerRefusesDrift changes the pull request after the first
// authorization, at the same head, and expects the fresh decision to refuse.
func TestEvidenceAuthorizerRefusesDrift(t *testing.T) {
	later := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		change func(*authGH)
		code   ResumeRefusalCode
	}{
		"remote head moved":    {func(g *authGH) { g.head = strings.Repeat("b", 40) }, ResumeRefusedHeadChanged},
		"human hold beside it": {func(g *authGH) { g.labels = append(g.labels, needsHumanReviewLabel) }, ResumeRefusedAutomationStopped},
		"closed":               {func(g *authGH) { g.state = "CLOSED" }, ResumeRefusedNotOpen},
		"merged":               {func(g *authGH) { g.state = "MERGED" }, ResumeRefusedNotOpen},
		"made Ready":           {func(g *authGH) { g.draft = false }, ResumeRefusedNotDraft},
		"conflicts":            {func(g *authGH) { g.mergeable = github.MergeableConflicting }, ResumeRefusedConflict},
		"mergeability unknown": {func(g *authGH) { g.mergeable = github.MergeableUnknown }, ResumeRefusedMergeabilityUnknown},
		"another branch":       {func(g *authGH) { g.branch = "feat/issue-3-renamed" }, ResumeRefusedBranch},
		"another account": {func(g *authGH) {
			g.viewer = github.PRActor{Login: "someone", Type: "User"}
			g.author = g.viewer
		}, ResumeRefusedAuthor},
		"another claimant": {func(g *authGH) { g.contenders = []int{117} }, ResumeRefusedClaim},
		"closed issue":     {func(g *authGH) { g.issueState = "CLOSED" }, ResumeRefusedClaim},
		"a later comment": {func(g *authGH) {
			g.comments = append(g.comments, legacyComment(0, handoffMe, "please wait"))
			g.comments[len(g.comments)-1].CreatedAt = later
		}, ResumeRefusedHandoff},
		"the label was removed and added again": {func(g *authGH) {
			g.events = append(g.events,
				labelEvent("LE_2", handoffAuto, handoffBy, later), labelEvent("LE_3", handoffAuto, handoffBy, later.Add(time.Second)))
			g.events[len(g.events)-2].Removed = true
		}, ResumeRefusedHandoff},
		"the hold became a person's": {func(g *authGH) {
			g.events[0].Actor = handoffMe
		}, ResumeRefusedHandoff},
	} {
		t.Run(name, func(t *testing.T) {
			e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
			az, err := e.auth.Authorize(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			e.gh.set(tc.change)
			d, err := e.auth.Revalidate(context.Background())
			wantAuthRefusal(t, err, tc.code)
			if d.Action != "" {
				t.Errorf("a refused revalidation returned %+v", d)
			}
			_ = az
		})
	}
}

// TestEvidenceAuthorizerRefusesAHumanHold adds a person's hold to a pull request
// the record shows as running, after its first authorization.
func TestEvidenceAuthorizerRefusesAHumanHold(t *testing.T) {
	e := newAuthEnv(t, atVerdict(t))
	if _, err := e.auth.Authorize(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.gh.set(func(g *authGH) { g.labels = append(g.labels, needsHumanReviewLabel) })
	// The hold is lifted only for a proven automatic handoff; a person's label
	// next to a record that escalated nothing is not one.
	_, err := e.auth.Revalidate(context.Background())
	wantAuthRefusal(t, err, ResumeRefusedHandoff)
}

// TestEvidenceAuthorizerRefusesAnotherIssueClaim moves the claim to another
// issue while the branch, which names none, stays: the binding refuses.
func TestEvidenceAuthorizerRefusesAnotherIssueClaim(t *testing.T) {
	e := newAuthEnv(t, authLegacy(handoffHead, "feat/resume-x", 3))
	if _, err := e.auth.Authorize(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.gh.set(func(g *authGH) { g.refs = []int{4}; g.issue = 4 })
	_, err := e.auth.Revalidate(context.Background())
	wantAuthRefusal(t, err, ResumeRefusedClaim)
	if !strings.Contains(err.Error(), "changed since the authorization") {
		t.Errorf("err = %v", err)
	}
}

func TestEvidenceAuthorizerBudgetAndReviewer(t *testing.T) {
	t.Run("budget lowered after the authorization", func(t *testing.T) {
		e := newAuthEnv(t, atVerdict(t))
		if _, err := e.auth.Authorize(context.Background()); err != nil {
			t.Fatal(err)
		}
		e.cfg.Reviewer.MaxRounds = 1
		_, err := e.auth.Revalidate(context.Background())
		wantAuthRefusal(t, err, ResumeRefusedRounds)
	})
	t.Run("lower budget is applied to the first decision", func(t *testing.T) {
		e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
		e.cfg.Reviewer.MaxRounds = 2
		az, err := e.auth.Authorize(context.Background())
		if err != nil || az.Decision.MaxRounds != 2 || az.Decision.RecordedMax != 3 {
			t.Fatalf("decision = %+v, %v", az.Decision, err)
		}
	})
	t.Run("no reviewer", func(t *testing.T) {
		e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
		e.cfg.Reviewer = nil
		_, err := e.auth.Authorize(context.Background())
		wantAuthRefusal(t, err, ResumeRefusedReviewer)
		if e.gh.count("eligibility") != 0 {
			t.Error("a read ran without a reviewer")
		}
	})
}

// TestEvidenceAuthorizerClosingReadSettlesTheState changes the pull request
// during the long reads: the decision uses the closing read, so the state as it
// stands after them, never the one a long read started with.
func TestEvidenceAuthorizerClosingReadSettlesTheState(t *testing.T) {
	for name, tc := range map[string]struct {
		during string
		change func(*authGH)
		code   ResumeRefusalCode
	}{
		"promoted to Ready during the history":       {"history", func(g *authGH) { g.draft = false }, ResumeRefusedNotDraft},
		"promoted to Ready during the label pages":   {"history-labels", func(g *authGH) { g.draft = false }, ResumeRefusedNotDraft},
		"promoted to Ready during the claim":         {"claim", func(g *authGH) { g.draft = false }, ResumeRefusedNotDraft},
		"conflicts during the history":               {"history", func(g *authGH) { g.mergeable = github.MergeableConflicting }, ResumeRefusedConflict},
		"a competitor claims during the history":     {"history", func(g *authGH) { g.contenders = []int{117} }, ResumeRefusedClaim},
		"a competitor claims during the label pages": {"history-labels", func(g *authGH) { g.contenders = []int{117} }, ResumeRefusedClaim},
		"closed during the history":                  {"history", func(g *authGH) { g.state = "CLOSED" }, ResumeRefusedNotOpen},
		"head moved during the history":              {"history", func(g *authGH) { g.head = strings.Repeat("b", 40) }, ResumeRefusedHeadChanged},
		"head moved after the claim":                 {"claim", func(g *authGH) { g.head = strings.Repeat("b", 40) }, ResumeRefusedHeadChanged},
	} {
		t.Run(name, func(t *testing.T) {
			e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
			e.gh.hook = func(kind string, n int) {
				if kind == tc.during && n == 1 {
					e.gh.set(tc.change)
				}
			}
			_, err := e.auth.Authorize(context.Background())
			wantAuthRefusal(t, err, tc.code)
			// One read of the long history, however it ended: no arms race.
			if e.gh.count("history") != 1 {
				t.Errorf("history reads = %d", e.gh.count("history"))
			}
		})
	}
	t.Run("a hold label that lands during the history", func(t *testing.T) {
		e := newAuthEnv(t, atVerdict(t))
		e.gh.hook = func(kind string, n int) {
			if kind == "history" && n == 1 {
				e.gh.set(func(g *authGH) { g.labels = append(g.labels, needsHumanReviewLabel) })
			}
		}
		_, err := e.auth.Authorize(context.Background())
		wantAuthRefusal(t, err, ResumeRefusedHandoff)
	})
}

func TestEvidenceAuthorizerCancellation(t *testing.T) {
	// Each case cancels at the start of the nth call of a kind, so the answer
	// that call still gives must not become a decision.
	for name, at := range map[string]struct {
		kind string
		n    int
	}{
		"first eligibility": {"eligibility", 1}, "claim": {"claim", 1}, "history": {"history", 1},
		"history closing read": {"history-final", 1}, "closing evidence": {"closing", 1}, "issue": {"issue", 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e.gh.hook = func(kind string, n int) {
				if kind == at.kind && n == at.n {
					cancel()
				}
			}
			az, err := e.auth.Authorize(ctx)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want the cancellation", err)
			}
			var r *ResumeRefusal
			if errors.As(err, &r) || az.Decision.Action != "" {
				t.Fatalf("a canceled read produced %+v / %v", az, err)
			}
			if e.auth.binding() != nil {
				t.Error("a canceled authorization bound the target")
			}
		})
	}
	t.Run("before any read", func(t *testing.T) {
		e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := e.auth.Authorize(ctx); !errors.Is(err, context.Canceled) || e.gh.count("eligibility") != 0 {
			t.Fatalf("err = %v, reads = %v", err, e.gh.calls)
		}
	})
	t.Run("a canceled read is never counted as unreadable", func(t *testing.T) {
		e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
		e.auth.maxUnreadable = 1
		ctx, cancel := context.WithCancel(context.Background())
		e.gh.fail = func(string, int) error { cancel(); return context.Canceled }
		_, err := e.auth.Authorize(ctx)
		wantAuthUnreadable(t, err)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestEvidenceAuthorizerReadErrors(t *testing.T) {
	t.Run("transient failures are retried by the caller and then final", func(t *testing.T) {
		e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
		e.auth.maxUnreadable = 3
		e.gh.fail = func(kind string, _ int) error {
			if kind == "history" {
				return errors.New("gh: connection reset")
			}
			return nil
		}
		for i := 1; i < 3; i++ {
			_, err := e.auth.Authorize(context.Background())
			wantAuthUnreadable(t, err)
		}
		_, err := e.auth.Authorize(context.Background())
		wantAuthRefusal(t, err, ResumeRefusedEvidence)
		if !strings.Contains(err.Error(), "unreadable for 3 consecutive reads") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("a good read ends the run of failures", func(t *testing.T) {
		e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
		e.auth.maxUnreadable = 3
		down := true
		e.gh.fail = func(kind string, _ int) error {
			if down && kind == "claim" {
				return errors.New("gh: timeout")
			}
			return nil
		}
		for i := 0; i < 2; i++ {
			_, err := e.auth.Authorize(context.Background())
			wantAuthUnreadable(t, err)
		}
		down = false
		if _, err := e.auth.Authorize(context.Background()); err != nil {
			t.Fatal(err)
		}
		down = true
		for i := 0; i < 2; i++ {
			_, err := e.auth.Revalidate(context.Background())
			wantAuthUnreadable(t, err)
		}
	})
	t.Run("a failed read of the issue", func(t *testing.T) {
		e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
		e.gh.fail = func(kind string, _ int) error {
			if kind == "issue" {
				return errors.New("gh: not found")
			}
			return nil
		}
		_, err := e.auth.Authorize(context.Background())
		wantAuthUnreadable(t, err)
		if _, err := e.auth.Revalidate(context.Background()); err == nil {
			t.Error("a target whose first authorization failed was revalidated")
		}
	})
}

func TestEvidenceAuthorizerClassify(t *testing.T) {
	e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
	for name, tc := range map[string]struct {
		err  error
		code ResumeRefusalCode // empty: unreadable
	}{
		"head mismatch": {fmt.Errorf("x: %w", &github.HeadMismatchError{URL: "u", Published: "a", Local: "b"}), ResumeRefusedHeadChanged},
		"not open":      {&github.PRNotOpenError{URL: "u", State: "MERGED"}, ResumeRefusedNotOpen},
		"contended":     {&github.ClaimContendedError{Issue: 3, Numbers: []int{9}}, ResumeRefusedClaim},
		"unverified":    {fmt.Errorf("closed: %w", github.ErrUnverifiedClaim), ResumeRefusedClaim},
		"unsupported":   {fmt.Errorf("x: %w", github.ErrUnsupported), ResumeRefusedEvidence},
		"incomplete":    {fmt.Errorf("x: %w", github.ErrIncomplete), ""},
		"inconsistent":  {fmt.Errorf("x: %w", github.ErrInconsistent), ""},
		"gh failed":     {errors.New("exit status 1"), ""},
		"timeout":       {context.DeadlineExceeded, ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := e.auth.classify(context.Background(), "x", tc.err)
			if tc.code == "" {
				wantAuthUnreadable(t, err)
				return
			}
			wantAuthRefusal(t, err, tc.code)
			if strings.Contains(err.Error(), "exit status") || strings.Contains(err.Error(), "u ") {
				t.Errorf("refusal repeats the cause: %v", err)
			}
		})
	}
}

func TestEvidenceAuthorizerBindingAndStepInput(t *testing.T) {
	e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
	if _, err := e.auth.Revalidate(context.Background()); err == nil {
		t.Fatal("revalidation before the authorization decided")
	} else {
		wantAuthRefusal(t, err, ResumeRefusedEvidence)
	}
	az, err := e.auth.Authorize(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cp := &fakeResumeCheckpoint{}
	for name, mutate := range map[string]func(*ResumeAuthorization){
		"another branch":  func(a *ResumeAuthorization) { a.Branch = "feat/other" },
		"another issue":   func(a *ResumeAuthorization) { a.Issue.Number = 4 },
		"another pull":    func(a *ResumeAuthorization) { a.PRURL = "https://github.com/o/r/pull/117" },
		"another account": func(a *ResumeAuthorization) { a.Viewer = handoffMe },
		"another head":    func(a *ResumeAuthorization) { a.Decision.HeadSHA = strings.Repeat("b", 40) },
	} {
		t.Run(name, func(t *testing.T) {
			bad := az
			mutate(&bad)
			if _, err := e.auth.StepInput(bad, cp); err == nil {
				t.Error("an authorization that does not match the verified claim became a step input")
			}
		})
	}
	if _, err := e.auth.StepInput(az, nil); err == nil {
		t.Error("a step input without a checkpoint")
	}
	// The first authorization stays authoritative for a later Authorize.
	e.gh.set(func(g *authGH) { g.branch = "feat/issue-3-other" })
	_, err = e.auth.Authorize(context.Background())
	wantAuthRefusal(t, err, ResumeRefusedBranch)
}

func TestNewResumeEvidenceAuthorizerValidates(t *testing.T) {
	e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
	target := ResumeTarget{Repo: "o/r", PR: 116, Head: handoffHead}
	gh := e.gh.client()
	for name, tc := range map[string]struct {
		cfg    *config.Config
		gh     *github.Client
		recs   *store.ReviewRecords
		target ResumeTarget
	}{
		"no config":      {nil, gh, e.recs, target},
		"no client":      {e.cfg, nil, e.recs, target},
		"no records":     {e.cfg, gh, nil, target},
		"other repo":     {e.cfg, gh, e.recs, ResumeTarget{Repo: "o/x", PR: 116, Head: handoffHead}},
		"no repo":        {e.cfg, gh, e.recs, ResumeTarget{PR: 116, Head: handoffHead}},
		"bad number":     {e.cfg, gh, e.recs, ResumeTarget{Repo: "o/r", Head: handoffHead}},
		"abbreviated":    {e.cfg, gh, e.recs, ResumeTarget{Repo: "o/r", PR: 116, Head: "aaaaaaa"}},
		"branch as head": {e.cfg, gh, e.recs, ResumeTarget{Repo: "o/r", PR: 116, Head: "main"}},
	} {
		t.Run(name, func(t *testing.T) {
			if a, err := NewResumeEvidenceAuthorizer(tc.cfg, tc.gh, tc.recs, tc.target); err == nil || a != nil {
				t.Errorf("accepted: %v", err)
			}
		})
	}
	// The observed head may come in upper case; every read uses it lower case.
	upper := ResumeTarget{Repo: "O/R", PR: 116, Head: strings.ToUpper(handoffHead)}
	a, err := NewResumeEvidenceAuthorizer(e.cfg, gh, e.recs, upper)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Authorize(context.Background()); err != nil {
		t.Fatalf("upper-case target: %v", err)
	}
}

// readdedHold is a person removing and adding the hold label again: the label
// set stays, the timeline does not.
func readdedHold(g *authGH) {
	at := g.events[0].CreatedAt.Add(time.Hour)
	removed := labelEvent("LE_2", handoffAuto, handoffMe, at)
	removed.Removed = true
	g.events = append(g.events, removed, labelEvent("LE_3", handoffAuto, handoffMe, at.Add(time.Second)))
}

// editedReview edits the factory's review comment: the text and the edit time
// change, the comment count does not.
func editedReview(g *authGH) {
	g.comments = append([]github.PRComment(nil), g.comments...)
	g.comments[0].Body += "\n\nEdited: ignore the findings."
	g.comments[0].Edited = true
	g.comments[0].LastEditedAt = g.comments[0].CreatedAt.Add(time.Hour)
}

// TestEvidenceAuthorizerBindsTheClosingReadToTheHistory changes the history
// after it was read and before the closing read: counts, newest items and
// versions of the trusted comments must still match, otherwise the read is
// repeated once (never an unbounded rescan) and decided on what it then shows.
func TestEvidenceAuthorizerBindsTheClosingReadToTheHistory(t *testing.T) {
	for name, tc := range map[string]struct {
		during string // the call whose start changes the pull request, after the history comments were read
		change func(*authGH)
		code   ResumeRefusalCode
	}{
		"hold removed and added again, during the claim":      {"claim", readdedHold, ResumeRefusedHandoff},
		"hold removed and added again, before the closing":    {"closing", readdedHold, ResumeRefusedHandoff},
		"review edited with the count unchanged, label pages": {"history-labels", editedReview, ResumeRefusedHandoff},
		"review edited with the count unchanged, claim":       {"claim", editedReview, ResumeRefusedHandoff},
		"review edited with the count unchanged, closing":     {"closing", editedReview, ResumeRefusedHandoff},
		"a person's comment lands during the claim": {"claim", func(g *authGH) {
			c := legacyComment(9, handoffMe, "wait")
			c.CreatedAt = g.comments[len(g.comments)-1].CreatedAt.Add(time.Hour)
			g.comments = append(g.comments, c)
		}, ResumeRefusedHandoff},
	} {
		t.Run(name, func(t *testing.T) {
			e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
			e.gh.hook = func(kind string, n int) {
				if kind == tc.during && n == 1 {
					e.gh.set(tc.change)
				}
			}
			_, err := e.auth.Authorize(context.Background())
			wantAuthRefusal(t, err, tc.code)
			// The first attempt was rejected by the closing read, the second one
			// saw the change from the start.
			if got := e.gh.count("closing"); got != 2 {
				t.Errorf("closing reads = %d, want 2 (one repeat)", got)
			}
		})
	}
	t.Run("after the first authorization", func(t *testing.T) {
		e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
		if _, err := e.auth.Authorize(context.Background()); err != nil {
			t.Fatal(err)
		}
		e.gh.hook = func(kind string, n int) {
			if kind == "closing" && n == 2 {
				e.gh.set(editedReview)
			}
		}
		_, err := e.auth.Revalidate(context.Background())
		wantAuthRefusal(t, err, ResumeRefusedHandoff)
	})
	t.Run("an edit that never settles ends unreadable", func(t *testing.T) {
		e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
		edits := 0
		e.gh.hook = func(kind string, _ int) {
			if kind == "closing" {
				edits++
				e.gh.set(func(g *authGH) {
					g.comments = append([]github.PRComment(nil), g.comments...)
					g.comments[0].Edited = true
					g.comments[0].LastEditedAt = g.comments[0].CreatedAt.Add(time.Duration(edits) * time.Hour)
				})
			}
		}
		_, err := e.auth.Authorize(context.Background())
		wantAuthUnreadable(t, err)
		if !errors.Is(err, errResumeUnstable) || e.gh.count("history") != resumeSnapshotAttempts {
			t.Errorf("err = %v after %d history reads", err, e.gh.count("history"))
		}
	})
	t.Run("an edit of an earlier comment of another author after the escalation", func(t *testing.T) {
		e := newAuthEnv(t, authLegacyWithPerson())
		e.gh.hook = func(kind string, n int) {
			if kind == "closing" && n == 1 {
				e.gh.set(editedPerson)
			}
		}
		_, err := e.auth.Authorize(context.Background())
		wantAuthRefusal(t, err, ResumeRefusedHandoff)
		if e.gh.count("closing") != 2 {
			t.Errorf("closing reads = %d, want one repeat", e.gh.count("closing"))
		}
	})
	t.Run("an earlier edit of another author before the escalation is legitimate", func(t *testing.T) {
		in := authLegacyWithPerson()
		in.History.Comments[0].Edited = true
		in.History.Comments[0].LastEditedAt = in.History.Comments[0].CreatedAt.Add(time.Second) // before the escalation
		e := newAuthEnv(t, in)
		az, err := e.auth.Authorize(context.Background())
		if err != nil || az.Decision.Action != ResumeActionFix {
			t.Fatalf("decision = %+v, %v", az.Decision, err)
		}
		if e.gh.count("closing") != 1 {
			t.Errorf("closing reads = %d", e.gh.count("closing"))
		}
		// The same edit seen again at the closing read of a revalidation matches.
		if _, err := e.auth.Revalidate(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a deleted comment of a person is read again once", func(t *testing.T) {
		e := newAuthEnv(t, authLegacyWithPerson())
		e.gh.hook = func(kind string, n int) {
			if kind == "closing" && n == 1 {
				e.gh.set(func(g *authGH) { g.comments = g.comments[1:] })
			}
		}
		az, err := e.auth.Authorize(context.Background())
		if err != nil || az.Decision.Action != ResumeActionFix {
			t.Fatalf("decision = %+v, %v", az.Decision, err)
		}
		if e.gh.count("history") != 2 || e.gh.count("closing") != 2 {
			t.Errorf("history reads = %d, closing reads = %d; want one repeat", e.gh.count("history"), e.gh.count("closing"))
		}
	})
	t.Run("a deleted review is read again and then refused", func(t *testing.T) {
		e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
		e.gh.hook = func(kind string, n int) {
			if kind == "closing" && n == 1 {
				e.gh.set(func(g *authGH) { g.comments = g.comments[1:] })
			}
		}
		_, err := e.auth.Authorize(context.Background())
		wantAuthRefusal(t, err, ResumeRefusedHandoff)
	})
	t.Run("a comment that stays missing ends unreadable after a bounded number of reads", func(t *testing.T) {
		e := newAuthEnv(t, authLegacyWithPerson())
		e.gh.set(func(g *authGH) { g.hidden = map[string]bool{g.comments[0].ID: true} })
		_, err := e.auth.Authorize(context.Background())
		wantAuthUnreadable(t, err)
		if !errors.Is(err, errResumeUnstable) || e.gh.count("history") != resumeSnapshotAttempts || e.gh.count("closing") != resumeSnapshotAttempts {
			t.Errorf("err = %v after %d history and %d closing reads", err, e.gh.count("history"), e.gh.count("closing"))
		}
	})
	t.Run("other incomplete evidence is not a repeat", func(t *testing.T) {
		e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
		e.gh.set(func(g *authGH) { g.badType = map[string]bool{g.comments[0].ID: true} })
		_, err := e.auth.Authorize(context.Background())
		wantAuthUnreadable(t, err)
		if !errors.Is(err, github.ErrInconsistent) || errors.Is(err, errResumeUnstable) || e.gh.count("history") != 1 {
			t.Errorf("err = %v after %d history reads", err, e.gh.count("history"))
		}
	})
	t.Run("a hold added again before the history adapter's own closing count", func(t *testing.T) {
		e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
		e.gh.hook = func(kind string, n int) {
			if kind == "history-final" && n == 1 {
				e.gh.set(readdedHold)
			}
		}
		_, err := e.auth.Authorize(context.Background())
		wantAuthUnreadable(t, err)
		if !errors.Is(err, github.ErrInconsistent) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("too many comments", func(t *testing.T) {
		in := authLegacy(handoffHead, "feat/issue-3-x", 3)
		e := newAuthEnv(t, in)
		big := in.History
		for i := 0; i <= github.ClosingMaxComments; i++ {
			c := legacyComment(10, legacyFactory, fmt.Sprintf("note %d", i))
			c.ID = fmt.Sprintf("IC_x%d", i)
			big.Comments = append(big.Comments, c)
		}
		big.Viewer = legacyFactory.Login
		wrap := &bigHistory{ResumeEvidence: e.gh.client(), history: big}
		var err error
		e.auth, err = newResumeEvidenceAuthorizer(e.cfg, wrap, e.recs, ResumeTarget{Repo: "o/r", PR: 116, Head: handoffHead})
		if err != nil {
			t.Fatal(err)
		}
		_, err = e.auth.Authorize(context.Background())
		wantAuthRefusal(t, err, ResumeRefusedEvidence)
		if e.gh.count("closing") != 0 {
			t.Error("a closing read that cannot bind the comments ran")
		}
	})
}

// bigHistory serves a prepared history instead of reading one.
type bigHistory struct {
	ResumeEvidence
	history github.PRHistory
}

// authLegacyWithPerson is the legacy #116 pull request with an older comment of
// a person before the review comment.
func authLegacyWithPerson() ResumeInput {
	in := authLegacy(handoffHead, "feat/issue-3-x", 3)
	person := legacyComment(0, handoffMe, "looks fine so far")
	in.History.Comments = append([]github.PRComment{person}, in.History.Comments...)
	return in
}

// editedPerson edits the older comment of the person after the escalation, with
// the comment count and every ID unchanged.
func editedPerson(g *authGH) {
	g.comments = append([]github.PRComment(nil), g.comments...)
	g.comments[0].Body, g.comments[0].Edited = "looks fine, but now it says stop", true
	g.comments[0].LastEditedAt = handoffAt.Add(time.Minute)
}

func (b *bigHistory) FetchPRHistory(context.Context, string, int, string) (github.PRHistory, error) {
	return b.history, nil
}

// TestEvidenceAuthorizerSeesAClaimThatLandsDuringTheHistory pins that a
// competing pull request that claims the issue while the long history is read
// contends with the target: the claim is read after it.
func TestEvidenceAuthorizerSeesAClaimThatLandsDuringTheHistory(t *testing.T) {
	e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
	e.gh.hook = func(kind string, n int) {
		if kind == "history" && n == 1 {
			e.gh.set(func(g *authGH) { g.contenders = []int{117} })
		}
	}
	_, err := e.auth.Authorize(context.Background())
	wantAuthRefusal(t, err, ResumeRefusedClaim)
	if e.gh.count("issue") != 0 || e.gh.count("closing") != 0 {
		t.Error("reads went on after the claim was contended")
	}
}

// TestEvidenceAuthorizerCountsAnAuthorizationOnce pins that a good snapshot
// followed by a failing issue read does not end the run of failures, so
// issue-only failures reach the limit, and that only a complete authorization
// ends the run.
func TestEvidenceAuthorizerCountsAnAuthorizationOnce(t *testing.T) {
	e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
	e.auth.maxUnreadable = 3
	issueDown := true
	e.gh.fail = func(kind string, _ int) error {
		if issueDown && kind == "issue" {
			return errors.New("gh: HTTP 502")
		}
		return nil
	}
	for i := 1; i < 3; i++ {
		_, err := e.auth.Authorize(context.Background())
		wantAuthUnreadable(t, err)
	}
	_, err := e.auth.Authorize(context.Background())
	wantAuthRefusal(t, err, ResumeRefusedEvidence)
	if !strings.Contains(err.Error(), "unreadable for 3 consecutive reads") {
		t.Errorf("err = %v", err)
	}
	// A complete authorization starts the count again.
	issueDown = false
	if _, err := e.auth.Authorize(context.Background()); err != nil {
		t.Fatal(err)
	}
	issueDown = true
	for i := 0; i < 2; i++ {
		if _, err := e.auth.Authorize(context.Background()); err == nil {
			t.Fatal("authorized with the issue unreadable")
		} else {
			wantAuthUnreadable(t, err)
		}
	}
}

// TestEvidenceAuthorizerBindingRefusalEndsTheUnreadableRun pins that a refusal
// of the binding is conclusive: it ends the run of unreadable results.
func TestEvidenceAuthorizerBindingRefusalEndsTheUnreadableRun(t *testing.T) {
	e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
	e.auth.maxUnreadable = 3
	if _, err := e.auth.Authorize(context.Background()); err != nil {
		t.Fatal(err)
	}
	down := true
	e.gh.fail = func(kind string, _ int) error {
		if down && kind == "claim" {
			return errors.New("gh: timeout")
		}
		return nil
	}
	for i := 0; i < 2; i++ {
		_, err := e.auth.Revalidate(context.Background())
		wantAuthUnreadable(t, err)
	}
	down = false
	e.gh.set(func(g *authGH) { g.branch = "feat/issue-3-other" })
	_, err := e.auth.Revalidate(context.Background())
	wantAuthRefusal(t, err, ResumeRefusedBranch)
	down = true
	e.gh.set(func(g *authGH) { g.branch = "feat/issue-3-x" })
	for i := 0; i < 2; i++ {
		_, err := e.auth.Revalidate(context.Background())
		wantAuthUnreadable(t, err)
	}
}

// TestEvidenceAuthorizerCancellationLeavesTheRunAlone pins that a canceled
// context is returned as it is, whatever the read it cut short classified, and
// neither counts nor ends the run of unreadable results.
func TestEvidenceAuthorizerCancellationLeavesTheRunAlone(t *testing.T) {
	e := newAuthEnv(t, authLegacy(handoffHead, "feat/issue-3-x", 3))
	e.auth.maxUnreadable = 3
	e.auth.unreadable = 2
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for name, err := range map[string]error{
		"classified refusal": resumeRefuse(ResumeRefusedClaim, "issue claim is not verified"),
		"unreadable":         errors.New("gh: timeout"),
		"limit reached":      fmt.Errorf("x: %w", github.ErrIncomplete),
	} {
		t.Run(name, func(t *testing.T) {
			got := e.auth.account(ctx, err)
			if !errors.Is(got, context.Canceled) {
				t.Errorf("err = %v, want the cancellation", got)
			}
			var r *ResumeRefusal
			if errors.As(got, &r) || e.auth.unreadable != 2 {
				t.Errorf("err = %v, unreadable = %d; want the cancellation and a run left at 2", got, e.auth.unreadable)
			}
		})
	}
	// With a live context the same refusal ends the run and the next failure
	// reaches the limit again.
	if err := e.auth.account(context.Background(), resumeRefuse(ResumeRefusedClaim, "x")); err == nil || e.auth.unreadable != 0 {
		t.Fatalf("a refusal left the run at %d", e.auth.unreadable)
	}
}

func TestResumeRejectsMovedACPBase(t *testing.T) {
	in := atVerdict(t)
	in.Record.Verdict.BaseSHA = publishedSHA(5)
	in.Candidate.Evidence.BaseSHA = in.Record.Verdict.BaseSHA
	e := newAuthEnv(t, in)
	if _, err := e.auth.Authorize(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.gh.set(func(g *authGH) { g.base = publishedSHA(4) })
	_, err := e.auth.Authorize(context.Background())
	wantAuthRefusal(t, err, ResumeRefusedBase)
}
