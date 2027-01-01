package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

var fakeAccounts = map[string]int{"factory": 7, "person": 8}

type fakeUpdates struct {
	t             *testing.T
	now           time.Time
	logs          *syncBuffer
	strict        bool
	rulesErr      error
	protection    string
	protectionErr error
	behind        func(head string) int
	compareErr    error
	main          string
	put           func(head string) error
	verify        func(previous, updated string) error
	rules, puts   int
	compares      int
	verified      []string
	created       time.Time
	viewer        string
	accountErr    error
	author        string
	unsigned      bool
	confirmErr    error
}

func newFakeUpdates(t *testing.T) *fakeUpdates {
	f := &fakeUpdates{t: t, now: time.Now(), logs: &syncBuffer{}, strict: true, protectionErr: errors.New("gh: Branch not protected (HTTP 404)"), main: publishedSHA(5), viewer: "factory", author: "factory"}
	f.behind = func(head string) int {
		if head == publishedSHA(0) {
			return 1
		}
		return 0
	}
	f.verify = func(string, string) error { return nil }
	return f
}

func (f *fakeUpdates) run(_ context.Context, args ...string) (string, error) {
	call := strings.Join(args, " ")
	switch {
	case strings.Contains(call, "/rules/branches/main"):
		f.rules++
		return fmt.Sprintf(`[{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":%t,"required_status_checks":[{"context":"test"}]}}]`, f.strict), f.rulesErr
	case strings.Contains(call, "/protection/required_status_checks"):
		return f.protection, f.protectionErr
	case strings.Contains(call, "/compare/main..."):
		f.compares++
		_, head, _ := strings.Cut(call, "main...")
		return fmt.Sprintf(`{"behind":%d,"main":"%s"}`, f.behind(head[:40]), f.main), f.compareErr
	case strings.Contains(call, "/update-branch"):
		f.puts++
		_, head, _ := strings.Cut(call, "expected_head_sha=")
		f.created = f.now
		return "{}", f.put(head)
	case strings.Contains(call, "viewer{databaseId}"):
		return fmt.Sprintf(`{"data":{"viewer":{"databaseId":%d}}}`, fakeAccounts[f.viewer]), f.accountErr
	case strings.HasPrefix(call, "api graphql ") && strings.Contains(call, " commit="):
		_, commit, _ := strings.Cut(call, " commit=")
		signature := `{"state":"VALID","wasSignedByGitHub":true}`
		if f.unsigned {
			signature = "null"
		}
		return fmt.Sprintf(`{"data":{"repository":{"object":{"oid":"%s","committedDate":"%s","author":{"user":{"databaseId":%d}},"signature":%s}}}}`,
			commit, f.created.UTC().Format(time.RFC3339), fakeAccounts[f.author], signature), f.confirmErr
	}
	f.t.Fatalf("unexpected call %q", call)
	return "", nil
}

func (f *fakeUpdates) updater() *branchUpdater {
	return &branchUpdater{
		client: github.NewClient(f.run), repo: "o/r", logger: slog.New(slog.NewTextHandler(f.logs, nil)),
		now: func() time.Time { return f.now },
		verify: func(_ context.Context, _, previous, updated string) error {
			f.verified = append(f.verified, previous+" "+updated)
			return f.verify(previous, updated)
		},
	}
}

type updateRun struct {
	*fakeUpdates
	*scriptedMonitor
	m      *mergeMonitor
	pr     github.PRSnapshot
	onPoll func(n int)
	reads  int
	err    error
}

func newUpdateRun(t *testing.T) *updateRun {
	head := publishedSHA(0)
	u := &updateRun{fakeUpdates: newFakeUpdates(t), scriptedMonitor: &scriptedMonitor{}, pr: snap("MERGEABLE", "OPEN", head)}
	u.put = func(string) error {
		u.pr.HeadSHA = publishedSHA(1)
		return nil
	}
	u.m = u.monitor(head)
	u.m.updates = u.updater()
	u.m.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		u.reads++
		return u.pr, u.err
	}
	polls := 0
	u.m.sleep = func(ctx context.Context, d time.Duration) error {
		polls++
		u.now = u.now.Add(d)
		if u.onPoll != nil {
			u.onPoll(polls)
		}
		if polls >= 60 {
			u.pr.State = "MERGED"
		}
		return ctx.Err()
	}
	return u
}

func (u *updateRun) mergeAfter(n int) {
	u.onPoll = func(poll int) {
		if poll == n {
			u.pr.State = "MERGED"
		}
	}
}

func TestMergeWaitUpdatesABehindBranch(t *testing.T) {
	for _, classic := range []bool{false, true} {
		t.Run(fmt.Sprintf("classic=%t", classic), func(t *testing.T) {
			u := newUpdateRun(t)
			if classic {
				u.strict, u.protection, u.protectionErr = false, `{"strict":true}`, nil
			}
			var checked []string
			u.m.onCI = func(_ context.Context, s github.PRSnapshot, _ *prRepairState) (conflictAction, error) {
				checked = append(checked, s.HeadSHA)
				return conflictAction{}, nil
			}
			u.mergeAfter(5)
			if got := u.m.run(context.Background()); got != monitorMerged {
				t.Fatalf("outcome = %v", got)
			}
			want := []string{publishedSHA(0) + " " + publishedSHA(1)}
			if u.puts != 1 || !reflect.DeepEqual(u.verified, want) || u.m.state.expectedHead != publishedSHA(1) {
				t.Fatalf("updates = %d, verified = %v, state = %+v", u.puts, u.verified, u.m.state)
			}
			if u.m.state.repairs != 0 || u.conflicts != 0 || len(u.reports) != 0 || u.m.state.update != (branchUpdate{}) {
				t.Fatalf("the update left repair state %+v, reports %v", u.m.state, u.reports)
			}
			if len(checked) < 2 || checked[0] != publishedSHA(0) || checked[len(checked)-1] != publishedSHA(1) {
				t.Fatalf("CI was checked for %v, want the updated head last", checked)
			}
		})
	}
}

func TestMergeWaitLeavesBranchWithoutStrictRule(t *testing.T) {
	u := newUpdateRun(t)
	u.strict = false
	u.mergeAfter(9)
	u.m.poll = time.Minute
	if got := u.m.run(context.Background()); got != monitorMerged || u.puts != 0 || u.compares != 0 {
		t.Fatalf("outcome = %v, updates = %d, comparisons = %d", got, u.puts, u.compares)
	}
	if u.rules != 9 {
		t.Fatalf("read the rule %d times in 9 polls, want at every poll", u.rules)
	}
	if text := logText(u.logs); text != "" {
		t.Fatalf("logs = %s", text)
	}
}

func TestBranchRuleRefreshFollowsItsAnswer(t *testing.T) {
	forbidden := errors.New("gh: Resource not accessible by personal access token (HTTP 403)")
	for name, tc := range map[string]struct {
		change func(*fakeUpdates)
		reads  int
	}{
		"required":     {change: func(*fakeUpdates) {}, reads: 1},
		"not required": {change: func(f *fakeUpdates) { f.strict = false }, reads: 10},
		"unreadable":   {change: func(f *fakeUpdates) { f.strict, f.protectionErr = false, forbidden }, reads: 10},
		"rules temporarily unavailable": {change: func(f *fakeUpdates) {
			f.strict, f.rulesErr, f.protectionErr = false, errors.New("gh: Bad Gateway (HTTP 502)"), forbidden
		}, reads: 10},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeUpdates(t)
			tc.change(f)
			u := f.updater()
			for i := 0; i < 20; i++ {
				u.required(context.Background())
				f.now = f.now.Add(15 * time.Second)
			}
			if f.rules != tc.reads {
				t.Fatalf("read the rule %d times in 5 minutes, want %d", f.rules, tc.reads)
			}
			f.strict, f.rulesErr = true, nil
			f.now = f.now.Add(branchRuleRetry)
			if !u.required(context.Background()) {
				t.Fatal("did not notice the required rule within 30 seconds")
			}
		})
	}
}

func TestMergeWaitReportsUnreadableRuleOnce(t *testing.T) {
	u := newUpdateRun(t)
	u.strict = false
	u.protectionErr = errors.New("gh: Resource not accessible by personal access token (HTTP 403)")
	u.mergeAfter(40)
	if got := u.m.run(context.Background()); got != monitorMerged || u.puts != 0 {
		t.Fatalf("outcome = %v, updates = %d", got, u.puts)
	}
	if u.rules < 2 || strings.Count(logText(u.logs), "cannot read whether main requires up-to-date branches") != 1 {
		t.Fatalf("rule reads = %d, logs = %s", u.rules, logText(u.logs))
	}
}

func TestMergeWaitUpdatesOnlyItsEligiblePR(t *testing.T) {
	for name, change := range map[string]func(*updateRun){
		"draft":        func(u *updateRun) { u.pr.IsDraft = true },
		"stopped":      func(u *updateRun) { u.pr.Labels = []string{automationStoppedLabel} },
		"held":         func(u *updateRun) { u.pr.Labels = []string{needsHumanReviewLabel} },
		"other head":   func(u *updateRun) { u.pr.HeadSHA = publishedSHA(2) },
		"fork":         func(u *updateRun) { u.pr.SameRepo = false },
		"other base":   func(u *updateRun) { u.pr.BaseRefName = "release" },
		"other branch": func(u *updateRun) { u.pr.HeadRefName = "feat/issue-8-x" },
		"ineligible":   func(u *updateRun) { u.m.updatable = func(github.PRSnapshot) bool { return false } },
		"up to date":   func(u *updateRun) { u.behind = func(string) int { return 0 }; u.pr.MergeStateStatus = "BEHIND" },
		"compare failed": func(u *updateRun) {
			u.compareErr = errors.New("gh: Bad Gateway (HTTP 502)")
		},
		"account unreadable": func(u *updateRun) {
			u.accountErr = errors.New("gh: Bad Gateway (HTTP 502)")
		},
		"held before the request": func(u *updateRun) {
			behind := u.behind
			u.behind = func(head string) int { u.pr.Labels = []string{needsHumanReviewLabel}; return behind(head) }
		},
		"conflict before the request": func(u *updateRun) {
			behind := u.behind
			u.behind = func(head string) int {
				u.pr.Mergeable = "CONFLICTING"
				return behind(head)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUpdateRun(t)
			change(u)
			u.mergeAfter(4)
			if got := u.m.run(context.Background()); got != monitorMerged || u.puts != 0 || len(u.reports) != 0 {
				t.Fatalf("outcome = %v, updates = %d, reports = %v", got, u.puts, u.reports)
			}
		})
	}
}

func TestMergeWaitKeepsExternalChangeHandling(t *testing.T) {
	rejected := errors.New("gh: expected head sha didn’t match current head ref. (HTTP 422)")
	for name, tc := range map[string]struct {
		put      error
		verify   error
		verified int
	}{
		"head changed during the update": {put: rejected},
		"new head has other changes":     {verify: git.ErrNotBranchUpdate, verified: 1},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUpdateRun(t)
			u.put = func(string) error { u.pr.HeadSHA = publishedSHA(2); return tc.put }
			u.verify = func(string, string) error { return tc.verify }
			u.onPoll = func(n int) {
				if n == 5 {
					u.pr.Mergeable = "CONFLICTING"
				}
			}
			if got := u.m.run(context.Background()); got != monitorEscalated {
				t.Fatalf("outcome = %v", got)
			}
			if u.puts != 1 || len(u.verified) != tc.verified || u.m.state.expectedHead != publishedSHA(0) ||
				!reflect.DeepEqual(u.reports, []escalationReason{conflictUnsafe}) {
				t.Fatalf("updates = %d, verified = %v, reports = %v, state = %+v", u.puts, u.verified, u.reports, u.m.state)
			}
		})
	}
}

func TestMergeWaitLeavesConflictingUpdateForRepair(t *testing.T) {
	u := newUpdateRun(t)
	u.put = func(string) error { return errors.New("gh: merge conflict between base and head (HTTP 422)") }
	u.onPoll = func(n int) {
		if n == 5 {
			u.pr.Mergeable = "CONFLICTING"
		}
	}
	u.action = func(_ int, s github.PRSnapshot) conflictAction {
		if s.HeadSHA != publishedSHA(0) {
			t.Fatalf("repair of %s", s.HeadSHA)
		}
		return conflictAction{stop: true, outcome: monitorHandoff}
	}
	if got := u.m.run(context.Background()); got != monitorHandoff || u.puts != 1 || u.conflicts != 1 || len(u.reports) != 0 {
		t.Fatalf("outcome = %v, updates = %d, repairs = %d, reports = %v", got, u.puts, u.conflicts, u.reports)
	}
}

func TestMergeWaitRereadsPRAfterUnknownResult(t *testing.T) {
	for name, landed := range map[string]bool{"landed": true, "lost": false} {
		t.Run(name, func(t *testing.T) {
			u := newUpdateRun(t)
			requested := 0
			u.put = func(string) error {
				if u.puts > 1 && u.reads <= requested+1 {
					t.Fatal("repeated the update without reading the PR again")
				}
				requested = u.reads
				if landed || u.puts == 2 {
					u.pr.HeadSHA = publishedSHA(1)
				}
				return errors.New("read tcp 10.0.0.2:5000->10.0.0.1:443: read: connection reset by peer")
			}
			u.mergeAfter(12)
			want := 2
			if landed {
				want = 1
			}
			if got := u.m.run(context.Background()); got != monitorMerged || u.puts != want || len(u.reports) != 0 || u.m.state.expectedHead != publishedSHA(1) {
				t.Fatalf("outcome = %v, updates = %d, reports = %v, state = %+v", got, u.puts, u.reports, u.m.state)
			}
		})
	}
}

func TestMergeWaitDoesNotAdoptManualUpdate(t *testing.T) {
	unsent := errors.New("net/http: TLS handshake timeout")
	unknown := errors.New("gh: Bad Gateway (HTTP 502)")
	rejected := errors.New("gh: expected head sha didn’t match current head ref. (HTTP 422)")
	for name, tc := range map[string]struct {
		failures []error
		after    time.Duration
		author   string
		unsigned bool
		verified int
	}{
		"requests never sent":                {failures: []error{unsent, unsent, unsent}, after: time.Hour, author: "factory"},
		"requests never sent, at once":       {failures: []error{unsent, unsent, unsent}, author: "factory"},
		"long after unknown results":         {failures: []error{unknown, unknown, unknown}, after: time.Hour, author: "factory", verified: 1},
		"long after unknown and rejected":    {failures: []error{unknown, rejected}, after: time.Hour, author: "factory", verified: 1},
		"another account, unknown result":    {failures: []error{unknown}, author: "person", verified: 1},
		"another account, accepted requests": {failures: []error{nil}, author: "person", verified: 1},
		"local merge, unknown result":        {failures: []error{unknown}, author: "factory", unsigned: true, verified: 1},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUpdateRun(t)
			var pressed bool
			u.put = func(string) error {
				if u.puts > len(tc.failures) {
					return unsent
				}
				return tc.failures[u.puts-1]
			}
			u.onPoll = func(int) {
				switch {
				case pressed:
					u.pr.Mergeable = "CONFLICTING"
				case u.puts >= len(tc.failures):
					u.now = u.now.Add(tc.after)
					u.created, u.author, u.unsigned, u.pr.HeadSHA, pressed = u.now, tc.author, tc.unsigned, publishedSHA(1), true
				}
			}
			if got := u.m.run(context.Background()); got != monitorEscalated {
				t.Fatalf("outcome = %v", got)
			}
			if u.puts != len(tc.failures) || len(u.verified) != tc.verified || u.m.state.expectedHead != publishedSHA(0) ||
				!reflect.DeepEqual(u.reports, []escalationReason{conflictUnsafe}) {
				t.Fatalf("updates = %d, verified = %v, reports = %v, state = %+v", u.puts, u.verified, u.reports, u.m.state)
			}
		})
	}
}

func TestMergeWaitJudgesUpdateByTheRequestingAccount(t *testing.T) {
	for _, author := range []string{"factory", "person"} {
		t.Run(author, func(t *testing.T) {
			u := newUpdateRun(t)
			u.put = func(string) error {
				u.viewer, u.author, u.pr.HeadSHA = "person", author, publishedSHA(1)
				return errors.New("gh: Bad Gateway (HTTP 502)")
			}
			u.onPoll = func(n int) {
				if n == 4 {
					u.pr.Mergeable = "CONFLICTING"
				}
			}
			u.action = func(int, github.PRSnapshot) conflictAction {
				return conflictAction{stop: true, outcome: monitorHandoff}
			}
			want, head, reports := monitorHandoff, publishedSHA(1), 0
			if author == "person" {
				want, head, reports = monitorEscalated, publishedSHA(0), 1
			}
			if got := u.m.run(context.Background()); got != want || u.puts != 1 || u.m.state.expectedHead != head || len(u.reports) != reports {
				t.Fatalf("outcome = %v, updates = %d, reports = %v, state = %+v", got, u.puts, u.reports, u.m.state)
			}
		})
	}
}

func TestMergeWaitKeepsAccountsOfPendingRequestsApart(t *testing.T) {
	u := newUpdateRun(t)
	start := u.now
	var requests []time.Duration
	u.put = func(string) error {
		requests = append(requests, u.now.Sub(start))
		if u.puts == 2 {
			u.author, u.pr.HeadSHA = "person", publishedSHA(1)
		}
		u.viewer = "person"
		return errors.New("gh: Bad Gateway (HTTP 502)")
	}
	u.mergeAfter(20)
	if got := u.m.run(context.Background()); got != monitorMerged || len(requests) != 2 || u.m.state.expectedHead != publishedSHA(1) {
		t.Fatalf("outcome = %v, requests at %v, state = %+v", got, requests, u.m.state)
	}
	if requests[1]-requests[0] <= branchUpdateSettle {
		t.Fatalf("requests at %v, want the second account to wait for the first request", requests)
	}
}

func TestMergeWaitAdoptsUpdateSeenLate(t *testing.T) {
	u := newUpdateRun(t)
	u.put = func(string) error { u.err = errors.New("gh: Bad Gateway (HTTP 502)"); return u.err }
	u.onPoll = func(n int) {
		switch n {
		case 2:
			u.now = u.now.Add(time.Hour)
			u.err, u.confirmErr, u.pr.HeadSHA = nil, errors.New("gh: Bad Gateway (HTTP 502)"), publishedSHA(1)
		case 3:
			u.confirmErr = nil
		case 5:
			u.pr.State = "MERGED"
		}
	}
	if got := u.m.run(context.Background()); got != monitorMerged || u.puts != 1 || len(u.verified) != 2 || u.m.state.expectedHead != publishedSHA(1) {
		t.Fatalf("outcome = %v, updates = %d, verified = %v, state = %+v", got, u.puts, u.verified, u.m.state)
	}
}

func TestMergeWaitBoundsUnansweredUpdates(t *testing.T) {
	u := newUpdateRun(t)
	start := u.now
	var requests []time.Duration
	u.put = func(string) error { requests = append(requests, u.now.Sub(start)); return nil }
	if got := u.m.run(context.Background()); got != monitorMerged || len(u.reports) != 0 {
		t.Fatalf("outcome = %v, reports = %v", got, u.reports)
	}
	if len(requests) < branchUpdateAttempts+1 || requests[branchUpdateAttempts]-requests[branchUpdateAttempts-1] < branchUpdateCooldown {
		t.Fatalf("requests at %v, want a pause after %d", requests, branchUpdateAttempts)
	}
}

func TestMergeWaitRetriesUnverifiedHead(t *testing.T) {
	u := newUpdateRun(t)
	u.verify = func(string, string) error {
		if len(u.verified) == 1 {
			return errors.New("fetch failed")
		}
		return nil
	}
	u.mergeAfter(6)
	if got := u.m.run(context.Background()); got != monitorMerged || len(u.verified) != 2 || len(u.reports) != 0 || u.m.state.expectedHead != publishedSHA(1) {
		t.Fatalf("outcome = %v, verified = %v, reports = %v, state = %+v", got, u.verified, u.reports, u.m.state)
	}
}

func TestMergeWaitEndsWhenFinalHeadCannotBeVerified(t *testing.T) {
	u := newUpdateRun(t)
	u.put = func(string) error {
		u.pr.HeadSHA, u.pr.State = publishedSHA(1), "MERGED"
		return nil
	}
	u.verify = func(string, string) error { return errors.New("fetch failed") }
	if got := u.m.run(context.Background()); got != monitorMerged || len(u.verified) != branchUpdateAttempts || u.m.state.expectedHead != publishedSHA(0) {
		t.Fatalf("outcome = %v, verified = %v, state = %+v", got, u.verified, u.m.state)
	}
}

func TestMergeWaitSettlesUpdateBeforeConflictRepair(t *testing.T) {
	u := newUpdateRun(t)
	u.put = func(string) error { u.pr.Mergeable = "CONFLICTING"; return nil }
	u.onPoll = func(n int) {
		if n == 3 {
			u.pr.HeadSHA = publishedSHA(1)
		}
	}
	u.action = func(_ int, s github.PRSnapshot) conflictAction {
		if s.HeadSHA != publishedSHA(1) {
			t.Fatalf("repair of %s while the update was landing", s.HeadSHA)
		}
		return conflictAction{stop: true, outcome: monitorHandoff}
	}
	if got := u.m.run(context.Background()); got != monitorHandoff || u.conflicts != 1 || len(u.reports) != 0 {
		t.Fatalf("outcome = %v, repairs = %d, reports = %v", got, u.conflicts, u.reports)
	}
}

func TestUpdatedHeadIsNotForeignAfterMergeWait(t *testing.T) {
	u := newUpdateRun(t)
	registry := newPRRegistry()
	state := registry.acquire(testPRURL)
	state.expectedHead = publishedSHA(0)
	u.m.state = state
	ctx, cancel := context.WithCancel(context.Background())
	u.onPoll = func(int) {
		if state.isExpectedHead(publishedSHA(1)) {
			cancel()
		}
	}
	if got := u.m.run(ctx); got != monitorCanceled {
		t.Fatalf("outcome = %v", got)
	}
	registry.release(testPRURL)

	conflicting := u.pr
	conflicting.Mergeable, conflicting.Labels = "CONFLICTING", []string{"agent:codex"}
	pr := trackedPR(9, conflicting.HeadSHA)
	pr.HeadRef = conflicting.HeadRefName
	repaired := 0
	c := &conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: registry,
		listOpen: func(context.Context) ([]github.PullRequest, error) { return []github.PullRequest{pr}, nil },
		snapshot: func(context.Context, string, string) (github.PRSnapshot, error) { return conflicting, nil },
		repair: func(_ context.Context, s github.PRSnapshot, state *prRepairState) (conflictAction, error) {
			repaired++
			if !state.isExpectedHead(s.HeadSHA) || state.externalHead != "" {
				t.Fatalf("repair state = %+v", state)
			}
			return conflictAction{head: publishedSHA(3)}, nil
		},
		report: func(_ context.Context, _ github.PRSnapshot, reason escalationReason, _ bool) bool {
			t.Fatalf("reported %s for the updated head", reason)
			return false
		},
	}
	if res := c.onIdle(context.Background()); repaired != 1 || res.Failed {
		t.Fatalf("idle pass = %+v, repairs = %d", res, repaired)
	}
}

func fakeArchiveSnapshots(t *testing.T, pr github.ArchivePR) func(head, state string) {
	t.Helper()
	requireProcessTier(t)
	dir := t.TempDir()
	testcmd.Install(t, filepath.Join(dir, "gh"), "archive-external-head-gh")
	t.Setenv("PATH", dir)
	t.Setenv("ARCHIVE_CALLS", filepath.Join(dir, "calls"))
	t.Setenv("ARCHIVE_VIEWED", filepath.Join(dir, "viewed"))
	t.Setenv("ARCHIVE_COMMENTED", filepath.Join(dir, "commented"))
	return func(head, state string) {
		raw := renderResponse("archive-external-head.json", map[string]any{
			"Number": pr.Number, "URL": pr.URL, "State": state, "Branch": pr.Branch, "Head": head, "Labels": `[{"name":"agent:claude"}]`,
		})
		raw = strings.Replace(raw, "CONFLICTING", "MERGEABLE", 1)
		t.Setenv("ARCHIVE_SNAPSHOT", raw)
		t.Setenv("ARCHIVE_BEFORE_COMMENT", raw)
	}
}

func TestArchiveWaitUpdatesABehindBranch(t *testing.T) {
	pr := testArchivePR(testPRURL, 2)
	pr.HeadSHA = publishedSHA(0)
	publish := fakeArchiveSnapshots(t, pr)
	publish(publishedSHA(0), "OPEN")

	u := newFakeUpdates(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	waiting, stop := context.WithCancel(ctx)
	u.put = func(string) error { stop(); return nil }
	registry := newPRRegistry()
	repair := &publishedRepair{repo: "o/r", logger: discardLogger(), updates: u.updater()}
	if got := waitForArchiveMerge(waiting, "o/r", pr, 0, 0, discardLogger(), registry, repair); got != PRCanceled || u.puts != 1 {
		t.Fatalf("archive wait = %v, updates = %d", got, u.puts)
	}
	publish(publishedSHA(1), "MERGED")
	if got := waitForArchiveMerge(ctx, "o/r", pr, 0, 0, discardLogger(), registry, repair); got != PRMerged || len(u.verified) != 1 {
		t.Fatalf("archive wait after the update = %v, verified = %v", got, u.verified)
	}
}

func TestResumedWaitUpdatesABehindBranch(t *testing.T) {
	e := newAuthEnv(t, atReview(t))
	p := reserveResumeFixture(t, e)
	u := newFakeUpdates(t)
	u.behind = func(head string) int {
		if head == e.auth.target.Head {
			return 1
		}
		return 0
	}
	current := readyResumeSnapshot(p, e.auth.target.Head)
	current.Mergeable = "MERGEABLE"
	u.put = func(string) error { current.HeadSHA = publishedSHA(1); return nil }
	p.d.repair.updates = u.updater()
	p.d.repair.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) { return current, nil }
	m := p.mergeMonitor(ResumeResult{Target: e.auth.target}, discardLogger(), prWrites{})
	m.onCI = nil
	polls := 0
	m.sleep = func(context.Context, time.Duration) error {
		if polls++; polls > 30 {
			t.Fatalf("monitor did not finish, logs = %s", logText(u.logs))
		}
		if m.state.isExpectedHead(publishedSHA(1)) {
			current.State = "MERGED"
		}
		return nil
	}
	if got := m.run(context.Background()); got != monitorMerged || u.puts != 1 || len(u.verified) != 1 {
		t.Fatalf("monitor = %v, updates = %d, verified = %v", got, u.puts, u.verified)
	}
}

func TestResumedWaitNeedsTheIssueClaimToUpdate(t *testing.T) {
	for name, lose := range map[string]func(*authEnv){
		"claimed by another PR": func(e *authEnv) { e.gh.contenders = []int{118} },
		"claim unreadable": func(e *authEnv) {
			e.gh.fail = func(kind string, _ int) error {
				if kind == "claim" {
					return errors.New("temporary upstream failure")
				}
				return nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newAuthEnv(t, atReview(t))
			p := reserveResumeFixture(t, e)
			u := newFakeUpdates(t)
			u.behind = func(string) int { return 1 }
			u.put = func(string) error { t.Error("updated a branch without a verified issue claim"); return nil }
			current := readyResumeSnapshot(p, e.auth.target.Head)
			current.Mergeable = "MERGEABLE"
			p.d.repair.updates = u.updater()
			p.d.repair.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) { return current, nil }
			lose(e)
			m := p.mergeMonitor(ResumeResult{Target: e.auth.target}, discardLogger(), prWrites{})
			polls := 0
			m.sleep = func(context.Context, time.Duration) error {
				if polls++; polls == 3 {
					current.State = "MERGED"
				} else if polls > 3 {
					t.Fatal("monitor did not finish")
				}
				return nil
			}
			if got := m.run(context.Background()); got != monitorMerged || u.puts != 0 || u.compares == 0 ||
				!strings.Contains(logText(u.logs), "issue claim is not verified") {
				t.Fatalf("monitor = %v, updates = %d, comparisons = %d, logs = %s", got, u.puts, u.compares, logText(u.logs))
			}
		})
	}
}

type updatedIssuePR struct {
	*resumeStepFixture
	dir       string
	mergeable string
	merged    bool
	failed    bool
	updates   *fakeUpdates
	worker    *issueWorker
	repairer  *conflictRepairer
	monitor   *mergeMonitor
}

func newUpdatedIssuePR(t *testing.T) *updatedIssuePR {
	t.Helper()
	f := newResumeStepFixture(t)
	gittest.AdvanceOrigin(t, f.remote)
	useResumePushTransport(t, f)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	bin := t.TempDir()
	testcmd.Install(t, filepath.Join(bin, "gh"), "failed-ci-gh")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	e := &updatedIssuePR{resumeStepFixture: f, dir: filepath.Join(t.TempDir(), "issue"), mergeable: "MERGEABLE", updates: newFakeUpdates(t)}
	gitFixture(t, f.clone, "worktree", "add", "-q", "-b", rsBranch, e.dir, "origin/"+rsBranch)

	e.updates.behind = func(head string) int {
		if head == f.head {
			return 1
		}
		return 0
	}
	e.updates.put = func(string) error { e.serverMerge(); return nil }
	updates := e.updates.updater()
	updates.verify, updates.repoDir = f.wm.VerifyBranchUpdate, f.clone
	e.worker = &issueWorker{cfg: &config.Config{Repo: "o/r"}, wm: f.wm, updates: updates}
	coder := func(int) runner.Coder { return f.coder }
	e.repairer = newHostRepairer(f.wm, "o/r", e.dir, rsBranch, "issue #97", taskPrompts{}, discardLogger(), coder)
	e.repairer.provider, e.repairer.newCICoder = "claude", coder
	e.repairer.prURL, e.repairer.expectedHead = rsPR, f.head
	e.repairer.snapshot = e.snapshot
	e.monitor = e.worker.newMonitor(f.in.Issue, taskPrompts{}, e.dir, rsBranch, rsPR, e.repairer, discardLogger())
	e.monitor.snapshot = e.snapshot
	e.monitor.report = func(_ context.Context, _ github.PRSnapshot, _ string, reason escalationReason) bool {
		t.Errorf("reported %s", reason)
		return true
	}
	return e
}

func (e *updatedIssuePR) serverMerge() {
	server := filepath.Join(e.t.TempDir(), "server")
	gitFixture(e.t, e.root, "clone", "-q", "-b", rsBranch, e.remote, server)
	gitFixture(e.t, server, "merge", "-q", "--no-ff", "--no-edit", "origin/main")
	gitFixture(e.t, server, "push", "-q", "origin", rsBranch)
}

func (e *updatedIssuePR) snapshot(context.Context, string, string) (github.PRSnapshot, error) {
	s := snap(e.mergeable, "OPEN", e.remoteHead())
	s.Number, s.URL, s.HeadRefName = 116, rsPR, rsBranch
	if e.merged {
		s.State = "MERGED"
	}
	runs := `{"total_count":0,"workflow_runs":[]}`
	if e.failed {
		runs = strings.NewReplacer(publishedSHA(0), s.HeadSHA, "feat/issue-7-x", rsBranch, `"number": 9`, `"number": 116`).Replace(observedRunsJSON)
	}
	e.t.Setenv("CI_RUNS", runs)
	return s, nil
}

func (e *updatedIssuePR) run(ctx context.Context, step func(poll int)) monitorOutcome {
	polls := 0
	e.monitor.sleep = func(ctx context.Context, d time.Duration) error {
		polls++
		if polls > 30 {
			e.t.Fatal("monitor did not finish")
		}
		e.updates.now = e.updates.now.Add(d)
		step(polls)
		return ctx.Err()
	}
	return e.monitor.run(ctx)
}

func TestIssueRepairsCIAndConflictAfterBranchUpdate(t *testing.T) {
	e := newUpdatedIssuePR(t)
	var updated, fixed string
	e.coderDoes(func(n int, _, dir string) (*runner.CoderResult, error) {
		if n == 1 {
			if head := gitFixture(t, dir, "rev-parse", "HEAD"); head != updated {
				t.Fatalf("CI repair started at %s, want the updated head %s", head, updated)
			}
			commitFix(t, dir, "ci-fix.txt")
			return fixSuccess()
		}
		if head := gitFixture(t, dir, "rev-parse", "HEAD"); head != fixed {
			t.Fatalf("conflict repair started at %s, want %s", head, fixed)
		}
		writeFixture(t, dir, fixtureTasks, "- [x] 1.1 Done\n- [x] 1.2 Open\n")
		e.mergeable = "MERGEABLE"
		return fixSuccess()
	})
	got := e.run(context.Background(), func(int) {
		head := e.repairer.expectedHead
		switch {
		case updated == "" && head != e.head:
			updated, e.failed = head, true
		case updated != "" && fixed == "" && head != updated:
			fixed, e.failed = head, false
			other := filepath.Join(t.TempDir(), "other")
			gitFixture(t, e.root, "clone", "-q", e.remote, other)
			writeFixture(t, other, fixtureTasks, "- [ ] 1.1 Done\n- [x] 1.2 Open\n")
			commitFixture(t, other, "other task")
			gitFixture(t, other, "push", "-q", "origin", "main")
			e.mergeable = "CONFLICTING"
		case fixed != "" && head != fixed:
			e.merged = true
		}
	})
	if got != monitorMerged || e.updates.puts != 1 || e.coder.calls() != 2 || e.repairer.repairs != 1 {
		t.Fatalf("outcome = %v, updates = %d, coder calls = %d, repairs = %d", got, e.updates.puts, e.coder.calls(), e.repairer.repairs)
	}
	if head := e.remoteHead(); head != e.repairer.expectedHead || gitFixture(t, e.dir, "rev-parse", "HEAD") != head {
		t.Fatalf("published head = %s, state = %+v", head, e.repairer.prRepairState)
	}
}

func TestIssueConflictRepairStartsAtUpdatedHead(t *testing.T) {
	e := newUpdatedIssuePR(t)
	e.monitor.onConflict = func(_ context.Context, s github.PRSnapshot) conflictAction {
		if head := gitFixture(t, e.dir, "rev-parse", "HEAD"); head != s.HeadSHA || head == e.head {
			t.Fatalf("local head = %s, PR head = %s", head, s.HeadSHA)
		}
		return conflictAction{stop: true, outcome: monitorHandoff}
	}
	if got := e.run(context.Background(), func(int) {
		if e.repairer.expectedHead != e.head {
			e.mergeable = "CONFLICTING"
		}
	}); got != monitorHandoff {
		t.Fatalf("outcome = %v", got)
	}
}

func TestIssueConflictStopsWhenCheckoutHasOtherCommits(t *testing.T) {
	e := newUpdatedIssuePR(t)
	commitFix(t, e.dir, "unpublished.txt")
	local := gitFixture(t, e.dir, "rev-parse", "HEAD")
	var reports []escalationReason
	e.monitor.report = func(_ context.Context, _ github.PRSnapshot, _ string, reason escalationReason) bool {
		reports = append(reports, reason)
		return true
	}
	got := e.run(context.Background(), func(int) {
		if e.repairer.expectedHead != e.head {
			e.mergeable = "CONFLICTING"
		}
	})
	if got != monitorEscalated || !reflect.DeepEqual(reports, []escalationReason{conflictUnsafe}) || gitFixture(t, e.dir, "rev-parse", "HEAD") != local {
		t.Fatalf("outcome = %v, reports = %v", got, reports)
	}
}

func TestBranchUpdateIsRecordedAsFactoryWork(t *testing.T) {
	e := newUpdatedIssuePR(t)
	env := startTeleEnv(t, 1, nil)
	tr := env.tele.beginIssue(1, e.in.Issue)
	tr.published(rsPR, rsBranch)
	tr.recordChangeSize(context.Background(), e.clone, e.head)
	tr.phaseMilestone(store.MilestoneReady, rsPR, e.head, store.ReadyConfirmed)
	if got := e.run(withTrace(context.Background(), tr), func(int) { e.merged = e.repairer.expectedHead != e.head }); got != monitorMerged {
		t.Fatalf("outcome = %v", got)
	}
	tr.finishMerged("merged")
	updated := e.remoteHead()
	run := runForIssue(t, env.runs(), e.in.Issue.Number)
	if len(run.ChangeSizes) != 2 {
		t.Fatalf("change sizes = %+v", run.ChangeSizes)
	}
	before, after := run.ChangeSizes[0], run.ChangeSizes[1]
	if after.HeadSHA != updated || after.Other != before.Other || after.Documentation != before.Documentation || after.Other.Added == 0 {
		t.Fatalf("change sizes = %+v, want the same size at %s", run.ChangeSizes, updated)
	}
	events := run.Phases.Events
	if len(events) != 2 || events[1].Kind != store.ReadyConfirmed || events[1].HeadSHA != updated {
		t.Fatalf("phase events = %+v", events)
	}
	var kinds []string
	for _, m := range run.DeliveryMilestones {
		if m.HeadSHA == updated {
			kinds = append(kinds, m.Kind)
		}
	}
	if !reflect.DeepEqual(kinds, []string{store.MilestoneHeadChanged, store.MilestoneReady}) {
		t.Fatalf("milestones of the updated head = %v", kinds)
	}
}

func TestIdleBranchUpdateIsRecordedAsFactoryWork(t *testing.T) {
	for name, tc := range map[string]struct {
		draft      bool
		milestones []string
		phases     []string
		afterReady time.Duration
	}{
		"ready": {false, []string{store.MilestoneHeadChanged, store.MilestoneReady}, []string{store.ReadyConfirmed}, 13 * time.Hour},
		"draft": {true, []string{store.MilestoneHeadChanged}, []string{store.DraftObserved}, time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			checkIdleBranchUpdateRecord(t, tc.draft, tc.milestones, tc.phases, tc.afterReady)
		})
	}
}

func checkIdleBranchUpdateRecord(t *testing.T, draft bool, milestones, phases []string, afterReady time.Duration) {
	e := newUpdatedIssuePR(t)
	start := time.Now()
	var elapsed atomic.Int64
	clock := func() time.Time { return start.Add(time.Duration(elapsed.Load())) }
	env := startTeleEnv(t, 1, clock)
	first := env.tele.beginIssue(1, e.in.Issue)
	first.published(rsPR, rsBranch)
	first.phaseMilestone(store.MilestoneReady, rsPR, e.head, store.ReadyConfirmed)
	elapsed.Store(int64(time.Hour))
	first.finishStopped()

	listed := trackedPR(116, e.head)
	listed.HeadRef = rsBranch
	c := &conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: newPRRegistry(), updates: e.worker.updates, tele: env.tele,
		listOpen: func(context.Context) ([]github.PullRequest, error) { return []github.PullRequest{listed}, nil },
		snapshot: func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
			s, err := e.snapshot(ctx, repo, url)
			s.Labels = listed.Labels
			s.IsDraft = draft && e.updates.puts > 0
			return s, err
		},
		claim: func(_ context.Context, repo string, number int, head string) (github.PRIssueClaim, error) {
			return github.PRIssueClaim{Repo: repo, PRNumber: number, PRURL: rsPR, HeadRef: rsBranch, HeadSHA: head, IssueNumber: e.in.Issue.Number}, nil
		},
	}
	for i := 0; i < 3; i++ {
		if res := c.onIdle(context.Background()); res != (IdleResult{}) {
			t.Fatalf("idle pass %d = %+v, logs = %s", i, res, logText(e.updates.logs))
		}
	}
	updated := e.remoteHead()
	if e.updates.puts != 1 || updated == e.head {
		t.Fatalf("updates = %d, head = %s", e.updates.puts, updated)
	}
	var accepted store.RunSummary
	runs := env.runs()
	for _, r := range runs {
		if r.RunID != first.sum.RunID {
			accepted = r
		}
	}
	if len(runs) != 2 || accepted.IssueNumber != e.in.Issue.Number || accepted.Status != store.StatusSucceeded || !accepted.SlotReleased() || len(accepted.Steps) != 0 {
		t.Fatalf("runs = %+v, want one finished update without a slot", runs)
	}
	if len(accepted.ChangeSizes) != 1 || accepted.ChangeSizes[0].HeadSHA != updated || accepted.ChangeSizes[0].Other.Added == 0 {
		t.Fatalf("change sizes = %+v, want %s", accepted.ChangeSizes, updated)
	}
	if got := milestoneKinds(accepted); !reflect.DeepEqual(got, milestones) || accepted.DeliveryMilestones[0].HeadSHA != updated {
		t.Fatalf("milestones = %+v", accepted.DeliveryMilestones)
	}
	var kinds []string
	for _, event := range accepted.Phases.Events {
		if event.HeadSHA == updated {
			kinds = append(kinds, event.Kind)
		}
	}
	if !reflect.DeepEqual(kinds, phases) || len(accepted.Phases.Events) != len(phases) {
		t.Fatalf("phase events = %+v, want %v at %s", accepted.Phases.Events, phases, updated)
	}
	outcomes := store.ReduceCycles(runs, nil, time.Now())
	if len(outcomes) != 1 || outcomes[0].Status != store.TaskWaiting {
		t.Fatalf("tasks = %+v, want one task that waits for merge", outcomes)
	}
	elapsed.Store(int64(13 * time.Hour))
	env = startTeleEnvAt(t, env.root, 1, clock)
	if !env.w.SettleCycle(accepted.CycleID, store.DeliveryEvidence{Kind: store.DeliveryMerged, PRURL: rsPR, At: env.w.Now(), HeadSHA: updated}) {
		t.Fatal("merge was not recorded")
	}
	env.close(5 * time.Second)
	file, err := store.ReadTasks(env.store().TasksPath())
	if err != nil || len(file.Tasks) != 1 {
		t.Fatalf("tasks = %+v, %v", file, err)
	}
	if p := file.Tasks[0].Phases; p == nil || p.AfterReady != afterReady {
		t.Fatalf("phases = %+v, want %s after Ready", p, afterReady)
	}
}
