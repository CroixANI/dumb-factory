package delivery

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

func (e *authEnv) admissionClient(ctx context.Context, args ...string) (string, error) {
	for _, a := range args {
		if strings.Contains(a, "timelineItems(last: 1, itemTypes: [REOPENED_EVENT])") {
			return fmt.Sprintf(`{"data":{"repository":{"issue":{"number":%d,"state":%q,"timelineItems":{"totalCount":2}}}}}`,
				e.gh.issue, e.gh.issueState), nil
		}
	}
	return e.gh.run(ctx, args...)
}

func TestPrepareResumeVerifiesTargetAndOpenIssue(t *testing.T) {
	for _, name := range []string{"eligible", "changed head", "human hold", "wrong issue", "closed issue", "unknown mergeability"} {
		t.Run(name, func(t *testing.T) {
			e := newAuthEnv(t, atReview(t))
			d := New(Options{Config: e.cfg, Owner: "o", Repo: "r", ReviewRecords: e.recs})
			client := github.NewClient(func(ctx context.Context, args ...string) (string, error) {
				for _, a := range args {
					if !strings.Contains(a, "timelineItems(last: 1, itemTypes: [REOPENED_EVENT])") {
						continue
					}
					switch name {
					case "wrong issue":
						return `{"data":{"repository":{"issue":{"number":999,"state":"OPEN","timelineItems":{"totalCount":0}}}}}`, nil
					case "closed issue":
						return fmt.Sprintf(`{"data":{"repository":{"issue":{"number":%d,"state":"CLOSED","timelineItems":{"totalCount":0}}}}}`, e.gh.issue), nil
					}
				}
				return e.admissionClient(ctx, args...)
			})
			switch name {
			case "changed head":
				e.gh.head = strings.Repeat("3", 40)
			case "human hold":
				e.gh.labels = append(e.gh.labels, needsHumanReviewLabel)
			case "unknown mergeability":
				e.gh.mergeable = github.MergeableUnknown
			}
			prepared, err := d.prepareResume(context.Background(), client, e.auth.target)
			switch name {
			case "eligible":
				if err != nil || prepared.Decision.Action != ResumeActionReview || prepared.Decision.Round != 1 ||
					prepared.Issue.Number != e.gh.issue || prepared.Issue.ReopenCount != 2 || prepared.PRURL != fmt.Sprintf("https://github.com/o/r/pull/%d", e.auth.target.PR) {
					t.Fatalf("preflight = %#v, %v", prepared, err)
				}
				if d.ResumeWatched(e.auth.target) {
					t.Fatal("read-only preflight acquired the PR")
				}
			case "changed head":
				wantAuthRefusal(t, err, ResumeRefusedHeadChanged)
			case "human hold":
				wantAuthRefusal(t, err, ResumeRefusedHandoff)
			case "wrong issue":
				wantAuthUnreadable(t, err)
			case "closed issue":
				wantAuthRefusal(t, err, ResumeRefusedClaim)
			case "unknown mergeability":
				wantAuthRefusal(t, err, ResumeRefusedMergeabilityUnknown)
			}
		})
	}
}

func TestPrepareResumeRefusesApprovalAboveLoweredBudget(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state store.ReviewEffectState
	}{
		{"unposted approval", store.ReviewEffectAbsent},
		{"posted approval pending confirmation", store.ReviewEffectPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := decisionInput(t, store.ReviewPhaseVerdict, store.ReviewVerdictApprove, 3)
			in.Record.Effects[0].State = tc.state
			in.Record.Effects[0].CommentID = ""
			if tc.state == store.ReviewEffectAbsent {
				in.History.Comments = nil
			}
			e := newAuthEnv(t, in)
			e.cfg.Reviewer.MaxRounds = 2
			before, err := e.recs.Load(in.Record.PR)
			if err != nil {
				t.Fatal(err)
			}
			d := New(Options{Config: e.cfg, Owner: "o", Repo: "r", ReviewRecords: e.recs})
			prepared, err := d.prepareResume(context.Background(), github.NewClient(e.admissionClient), e.auth.target)
			wantAuthRefusal(t, err, ResumeRefusedRounds)
			if prepared != nil || d.ResumeWatched(e.auth.target) {
				t.Fatal("preflight admitted an approval above the lowered budget")
			}
			after, err := e.recs.Load(in.Record.PR)
			if err != nil || !reflect.DeepEqual(after, before) || !e.gh.draft || len(e.gh.comments) != len(in.History.Comments) {
				t.Fatalf("preflight changed the record or pull request: %v", err)
			}
		})
	}
}

func TestPreparedResumeSharesMergeMonitorRegistry(t *testing.T) {
	e := newAuthEnv(t, atReview(t))
	d := New(Options{Config: e.cfg, Owner: "o", Repo: "r", ReviewRecords: e.recs})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := github.NewClient(e.admissionClient)
	prepared, err := d.prepareResume(ctx, client, e.auth.target)
	if err != nil {
		t.Fatal(err)
	}
	watchedURL := strings.Replace(prepared.PRURL, "/o/r/", "/O/R/", 1)
	if d.registry.acquire(watchedURL) == nil || !d.ResumeWatched(e.auth.target) || prepared.Reserve() {
		t.Fatal("resume did not observe the ordinary monitor's PR claim")
	}
	d.registry.release(watchedURL)
	if !prepared.Reserve() {
		t.Fatal("released ordinary monitor still holds the PR")
	}
	defer prepared.Release()

	waiting, merged := make(chan struct{}), make(chan struct{})
	d.repair.snapshot = func(ctx context.Context, _, url string) (github.PRSnapshot, error) {
		close(waiting)
		select {
		case <-ctx.Done():
			return github.PRSnapshot{}, ctx.Err()
		case <-merged:
			return github.PRSnapshot{URL: url, Number: e.auth.target.PR, URLVerified: true, State: "MERGED"}, nil
		}
	}
	done := make(chan Result, 1)
	go func() {
		done <- issueMonitorResult(prepared.mergeMonitor(ResumeResult{Target: e.auth.target}, discardLogger(), prWrites{}).run(ctx))
	}()
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal("resumed merge monitor did not start")
	}
	if !d.ResumeWatched(e.auth.target) || d.registry.acquire(watchedURL) != nil {
		t.Error("resumed merge monitor lost its PR reservation")
	}
	close(merged)
	select {
	case result := <-done:
		if result != ResultMerged {
			t.Fatalf("resumed merge monitor = %s", result)
		}
	case <-ctx.Done():
		t.Fatal("resumed merge monitor did not finish")
	}
}

func (f *resumeExecutionFixture) wantPromotionPreflight(t *testing.T, head string) {
	t.Helper()
	f.wantRoundPromotionPreflight(t, head, 2)
}

func (f *resumeExecutionFixture) wantRoundPromotionPreflight(t *testing.T, head string, round int) {
	t.Helper()
	d := New(Options{Config: f.cfg, Owner: "o", Repo: "r", ReviewRecords: f.recs})
	before, revision := len(f.effects), f.record().Revision
	c, err := d.prepareResume(context.Background(), github.NewClient(f.admissionClient), ResumeTarget{Repo: "o/r", PR: handoffPR, Head: head})
	if err != nil || c.Decision.Action != ResumeActionPromote || c.Decision.Round != round || c.Issue.Number != 97 {
		t.Fatalf("journal admission = %#v, %v", c, err)
	}
	if len(f.effects) != before || f.record().Revision != revision {
		t.Fatal("admission modified an unfinished promotion")
	}
}
