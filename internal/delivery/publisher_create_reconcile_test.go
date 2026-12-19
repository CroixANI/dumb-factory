package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// createReconcileStart is the clock reading the publisher takes before it runs
// gh pr create.
var createReconcileStart = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

// lookupNode is one pull request node of the candidate lookup.
type lookupNode struct {
	Number            int            `json:"number"`
	URL               string         `json:"url"`
	State             string         `json:"state"`
	Title             string         `json:"title"`
	Body              string         `json:"body"`
	IsDraft           *bool          `json:"isDraft,omitempty"`
	IsCrossRepository *bool          `json:"isCrossRepository,omitempty"`
	BaseRefName       string         `json:"baseRefName"`
	HeadRefName       string         `json:"headRefName"`
	HeadRefOid        string         `json:"headRefOid"`
	CreatedAt         string         `json:"createdAt"`
	Author            *viewOwner     `json:"author"`
	HeadRepository    *nameWithOwner `json:"headRepository"`
	Milestone         *lookupMile    `json:"milestone"`
}

type (
	nameWithOwner struct {
		NameWithOwner string `json:"nameWithOwner"`
	}
	lookupMile struct {
		Title  string `json:"title"`
		Number int    `json:"number"`
	}
)

// exactNode is the pull request that the options of createReconcileOpts
// would have produced.
func exactNode() lookupNode {
	return lookupNode{
		Number: 7, URL: labelTestURL, State: "OPEN", Title: "t", Body: "b\n\nCloses #5",
		IsDraft: boolPtr(false), IsCrossRepository: boolPtr(false),
		BaseRefName: "main", HeadRefName: "feat/x", HeadRefOid: testSHA,
		CreatedAt: createReconcileStart.Add(2 * time.Second).Format(time.RFC3339),
		Author:    &viewOwner{"me"}, HeadRepository: &nameWithOwner{"o/r"},
		Milestone: &lookupMile{Title: "m1", Number: 3},
	}
}

func createReconcileOpts() publishOptions {
	return publishOptions{
		Repo: "o/r", WorkDir: "/w", Branch: "feat/x", IssueNumber: 5, Milestone: "m1",
		Title: "t", Body: "b",
	}
}

func boolPtr(b bool) *bool { return &b }

// lookupResponse renders the GraphQL answer for nodes.
func lookupResponse(viewer string, hasNext bool, nodes ...lookupNode) string {
	b, _ := json.Marshal(map[string]any{"data": map[string]any{
		"viewer": map[string]string{"login": viewer},
		"repository": map[string]any{"pullRequests": map[string]any{
			"pageInfo": map[string]bool{"hasNextPage": hasNext},
			"nodes":    nodes,
		}},
	}})
	return string(b)
}

// createGH scripts gh for a lost gh pr create response. create is the result
// of the create call, lookup the GraphQL answer, view the PR read after it.
type createGH struct {
	create    func() (string, error)
	lookup    func() (string, error)
	view      func(n int) (string, error)
	editErr   error
	onCreate  func()
	afterFind func()
}

func (s createGH) fake() *fakeRunner {
	views := 0
	return &fakeRunner{respond: func(args []string) (string, error) {
		switch {
		case hasArgs(args, "pr", "create"):
			if s.onCreate != nil {
				s.onCreate()
			}
			return s.create()
		case hasArgs(args, "api", "graphql"):
			defer func() {
				if s.afterFind != nil {
					s.afterFind()
				}
			}()
			return s.lookup()
		case hasArgs(args, "pr", "view"):
			views++
			if s.view != nil {
				return s.view(views)
			}
			return healthyView(false).json()
		case hasArgs(args, "label", "list"):
			return "[]", nil
		case hasArgs(args, "label", "create"):
			return "", nil
		case hasArgs(args, "pr", "edit"):
			return "", s.editErr
		}
		return "", nil
	}}
}

var errLostCreate = errors.New("response lost")

// lostCreate is a gh pr create that GitHub may have applied before failing.
func lostCreate() (string, error) { return "", errLostCreate }

func newReconcilePublisher(t *testing.T, gh *fakeRunner) (*publisher, *fakeRunner) {
	t.Helper()
	git := cleanGit("1")
	pub := newTestPublisher(t, gh, git)
	pub.now = func() time.Time { return createReconcileStart }
	return pub, git
}

func publishReconcile(ctx context.Context, t *testing.T, gh *fakeRunner, mutate func(*publishOptions)) (string, error) {
	t.Helper()
	pub, _ := newReconcilePublisher(t, gh)
	opts := createReconcileOpts()
	if mutate != nil {
		mutate(&opts)
	}
	return pub.publishPR(ctx, opts)
}

func hasWrite(calls [][]string) bool {
	return countCalls(calls, "pr", "edit")+countCalls(calls, "label", "create")+countCalls(calls, "pr", "comment") > 0
}

// A create that fails without any lookup evidence keeps the original error;
// this is the behavior that the reconciliation must preserve elsewhere.
func TestPublishPRCreateFailureWithoutEvidenceKeepsError(t *testing.T) {
	gh := createGH{create: lostCreate, lookup: func() (string, error) {
		return lookupResponse("me", false), nil
	}}.fake()
	url, err := publishReconcile(context.Background(), t, gh, func(o *publishOptions) { o.CoderProvider = "claude" })
	if url != "" || err == nil || err.Error() != "gh pr create: response lost" || !errors.Is(err, errLostCreate) {
		t.Fatalf("publishPR = %q, %v; want the original create error", url, err)
	}
	if countCalls(gh.calls, "pr", "create") != 1 {
		t.Errorf("create was repeated: %v", gh.calls)
	}
	if hasWrite(gh.calls) {
		t.Errorf("wrote after an unconfirmed create: %v", gh.calls)
	}
}

func TestPublishPRSuccessReadsNothingExtra(t *testing.T) {
	gh := createGH{
		create: func() (string, error) { return labelTestURL + "\n", nil },
		lookup: func() (string, error) { t.Error("lookup after a successful create"); return "", nil },
	}.fake()
	url, err := publishReconcile(context.Background(), t, gh, nil)
	if err != nil || url != labelTestURL {
		t.Fatalf("publishPR = %q, %v", url, err)
	}
	if len(gh.calls) != 1 {
		t.Errorf("gh calls = %v, want only the create", gh.calls)
	}
}

func TestPublishPRConfirmsAppliedCreate(t *testing.T) {
	for name, create := range map[string]func() (string, error){
		"error":       lostCreate,
		"missing URL": func() (string, error) { return "created, no link", nil },
	} {
		t.Run(name, func(t *testing.T) {
			gh := createGH{create: create, lookup: func() (string, error) {
				return lookupResponse("me", false, exactNode()), nil
			}}.fake()
			url, err := publishReconcile(context.Background(), t, gh, nil)
			if err != nil || url != labelTestURL {
				t.Fatalf("publishPR = %q, %v; want the confirmed PR", url, err)
			}
			if countCalls(gh.calls, "pr", "create") != 1 || countCalls(gh.calls, "api", "graphql") != 1 ||
				countCalls(gh.calls, "pr", "view") != 1 || len(gh.calls) != 3 {
				t.Errorf("calls = %v, want one create, one lookup and one guard read", gh.calls)
			}
			if hasWrite(gh.calls) {
				t.Errorf("unexpected write: %v", gh.calls)
			}
		})
	}
}

func TestPublishPRConfirmedCreateContinuesWithLabels(t *testing.T) {
	gh := createGH{create: lostCreate, lookup: func() (string, error) {
		return lookupResponse("me", false, exactNode()), nil
	}}.fake()
	url, err := publishReconcile(context.Background(), t, gh, func(o *publishOptions) {
		o.CoderProvider, o.CoderModel, o.CoderEffort = "claude", "sonnet", "high"
	})
	if err != nil || url != labelTestURL {
		t.Fatalf("publishPR = %q, %v", url, err)
	}
	var edits []string
	for _, c := range gh.calls {
		if hasArgs(c, "pr", "edit") {
			edits = append(edits, c[len(c)-1])
		}
	}
	wantLabels(t, edits, "agent:claude", "model:sonnet", "effort:high")
	if countCalls(gh.calls, "pr", "create") != 1 || countCalls(gh.calls, "api", "graphql") != 1 {
		t.Errorf("create or lookup repeated: %v", gh.calls)
	}
	// One guard read right after the lookup plus one fresh read per label.
	if n := countCalls(gh.calls, "pr", "view"); n != 4 {
		t.Errorf("PR reads = %d, want 4; calls %v", n, gh.calls)
	}
}

func TestPublishPRConfirmsDraftAndMilestoneVariants(t *testing.T) {
	t.Run("draft", func(t *testing.T) {
		n := exactNode()
		n.IsDraft = boolPtr(true)
		gh := createGH{create: lostCreate, view: viewSeq(healthyView(true)), lookup: func() (string, error) {
			return lookupResponse("me", false, n), nil
		}}.fake()
		url, err := publishReconcile(context.Background(), t, gh, func(o *publishOptions) { o.Draft = true })
		if err != nil || url != labelTestURL {
			t.Fatalf("publishPR = %q, %v", url, err)
		}
	})
	t.Run("no milestone requested", func(t *testing.T) {
		n := exactNode()
		n.Milestone = nil
		gh := createGH{create: lostCreate, lookup: func() (string, error) {
			return lookupResponse("me", false, n), nil
		}}.fake()
		url, err := publishReconcile(context.Background(), t, gh, func(o *publishOptions) {
			o.Milestone, o.IssueNumber, o.Body = "", 0, "b\n\nCloses #5"
		})
		if err != nil || url != labelTestURL {
			t.Fatalf("publishPR = %q, %v", url, err)
		}
	})
	t.Run("viewer and author match case-insensitively", func(t *testing.T) {
		n := exactNode()
		n.Author = &viewOwner{"ME"}
		gh := createGH{create: lostCreate, lookup: func() (string, error) {
			return lookupResponse("me", false, n), nil
		}}.fake()
		if url, err := publishReconcile(context.Background(), t, gh, nil); err != nil || url != labelTestURL {
			t.Fatalf("publishPR = %q, %v", url, err)
		}
	})
	t.Run("uppercase head is the same commit", func(t *testing.T) {
		n := exactNode()
		n.HeadRefOid = strings.ToUpper(testSHA)
		gh := createGH{create: lostCreate, lookup: func() (string, error) {
			return lookupResponse("me", false, n), nil
		}}.fake()
		if url, err := publishReconcile(context.Background(), t, gh, nil); err != nil || url != labelTestURL {
			t.Fatalf("publishPR = %q, %v", url, err)
		}
	})
	t.Run("clock skew inside the allowance", func(t *testing.T) {
		for _, d := range []time.Duration{-time.Minute, time.Minute} {
			n := exactNode()
			n.CreatedAt = createReconcileStart.Add(d).Format(time.RFC3339)
			gh := createGH{create: lostCreate, lookup: func() (string, error) {
				return lookupResponse("me", false, n), nil
			}}.fake()
			if url, err := publishReconcile(context.Background(), t, gh, nil); err != nil || url != labelTestURL {
				t.Fatalf("skew %v: publishPR = %q, %v", d, url, err)
			}
		}
	})
}

// Every unsafe or ambiguous lookup keeps the original error, never creates
// again and never writes.
func TestPublishPRDoesNotAdoptUnsafeCandidates(t *testing.T) {
	mutate := func(f func(*lookupNode)) func() (string, error) {
		return func() (string, error) {
			n := exactNode()
			f(&n)
			return lookupResponse("me", false, n), nil
		}
	}
	tests := map[string]func() (string, error){
		"no candidate":   func() (string, error) { return lookupResponse("me", false), nil },
		"two candidates": func() (string, error) { return lookupResponse("me", false, exactNode(), exactNode()), nil },
		"more pages":     func() (string, error) { return lookupResponse("me", true, exactNode()), nil },
		"other viewer": func() (string, error) {
			return lookupResponse("someone-else", false, exactNode()), nil
		},
		"empty viewer":     func() (string, error) { return lookupResponse("", false, exactNode()), nil },
		"foreign author":   mutate(func(n *lookupNode) { n.Author = &viewOwner{"mallory"} }),
		"missing author":   mutate(func(n *lookupNode) { n.Author = nil }),
		"empty author":     mutate(func(n *lookupNode) { n.Author = &viewOwner{""} }),
		"closed":           mutate(func(n *lookupNode) { n.State = "CLOSED" }),
		"merged":           mutate(func(n *lookupNode) { n.State = "MERGED" }),
		"unknown state":    mutate(func(n *lookupNode) { n.State = "" }),
		"wrong draft":      mutate(func(n *lookupNode) { n.IsDraft = boolPtr(true) }),
		"missing draft":    mutate(func(n *lookupNode) { n.IsDraft = nil }),
		"other head":       mutate(func(n *lookupNode) { n.HeadRefOid = strings.Repeat("a", 40) }),
		"short head":       mutate(func(n *lookupNode) { n.HeadRefOid = testSHA[:12] }),
		"other branch":     mutate(func(n *lookupNode) { n.HeadRefName = "feat/y" }),
		"other base":       mutate(func(n *lookupNode) { n.BaseRefName = "develop" }),
		"cross repository": mutate(func(n *lookupNode) { n.IsCrossRepository = boolPtr(true) }),
		"missing cross":    mutate(func(n *lookupNode) { n.IsCrossRepository = nil }),
		"fork head":        mutate(func(n *lookupNode) { n.HeadRepository = &nameWithOwner{"fork/r"} }),
		"no head repo":     mutate(func(n *lookupNode) { n.HeadRepository = nil }),
		"other title":      mutate(func(n *lookupNode) { n.Title = "t " }),
		"other body":       mutate(func(n *lookupNode) { n.Body = "b" }),
		"no milestone":     mutate(func(n *lookupNode) { n.Milestone = nil }),
		"other milestone":  mutate(func(n *lookupNode) { n.Milestone = &lookupMile{Title: "m2", Number: 4} }),
		"foreign URL":      mutate(func(n *lookupNode) { n.URL = "https://github.com/x/y/pull/7" }),
		"URL number":       mutate(func(n *lookupNode) { n.URL = "https://github.com/o/r/pull/8" }),
		"no URL":           mutate(func(n *lookupNode) { n.URL = "" }),
		"zero number":      mutate(func(n *lookupNode) { n.Number = 0; n.URL = "" }),
		"future":           mutate(func(n *lookupNode) { n.CreatedAt = createReconcileStart.Add(time.Hour).Format(time.RFC3339) }),
		"missing pageInfo": func() (string, error) {
			return strings.Replace(lookupResponse("me", false, exactNode()), `"pageInfo":{"hasNextPage":false}`, `"pageInfo":{}`, 1), nil
		},
		"null pageInfo": func() (string, error) {
			return strings.Replace(lookupResponse("me", false, exactNode()), `"pageInfo":{"hasNextPage":false}`, `"pageInfo":null`, 1), nil
		},
		"preexisting":      mutate(func(n *lookupNode) { n.CreatedAt = createReconcileStart.Add(-time.Hour).Format(time.RFC3339) }),
		"no creation time": mutate(func(n *lookupNode) { n.CreatedAt = "" }),
		"bad creation":     mutate(func(n *lookupNode) { n.CreatedAt = "yesterday" }),
		"lookup error":     func() (string, error) { return "", errors.New("rate limited") },
		"malformed":        func() (string, error) { return "{", nil },
		"empty":            func() (string, error) { return "", nil },
		"no data":          func() (string, error) { return `{"data":null}`, nil },
		"graphql errors": func() (string, error) {
			return strings.Replace(lookupResponse("me", false, exactNode()), `{"data"`, `{"errors":[{"message":"partial"}],"data"`, 1), nil
		},
	}
	for name, lookup := range tests {
		t.Run(name, func(t *testing.T) {
			gh := createGH{create: lostCreate, lookup: lookup}.fake()
			url, err := publishReconcile(context.Background(), t, gh, func(o *publishOptions) { o.CoderProvider = "claude" })
			if url != "" || err == nil || err.Error() != "gh pr create: response lost" || !errors.Is(err, errLostCreate) {
				t.Fatalf("publishPR = %q, %v; want the original create error", url, err)
			}
			if countCalls(gh.calls, "pr", "create") != 1 || countCalls(gh.calls, "api", "graphql") != 1 || len(gh.calls) != 2 {
				t.Errorf("calls = %v, want exactly one create and one lookup", gh.calls)
			}
		})
	}
}

func TestPublishPRRequiresFreshGuardAfterCandidate(t *testing.T) {
	hold := healthyView(false)
	hold.Labels = []viewLabel{{"needs-human-review"}}
	stopped := healthyView(false)
	stopped.Labels = []viewLabel{{"automation-stopped"}}
	moved := healthyView(false)
	moved.HeadRefOid = strings.Repeat("b", 40)
	closed := healthyView(false)
	closed.State = "CLOSED"
	draft := healthyView(true) // a Draft where a Ready PR was requested
	noDraft := healthyView(false)
	noDraft.IsDraft = nil
	many := healthyView(false)
	for i := 0; i < 100; i++ {
		many.Labels = append(many.Labels, viewLabel{fmt.Sprintf("l%d", i)})
	}
	unnamed := healthyView(false)
	unnamed.Labels = []viewLabel{{" "}}
	crossRepo := healthyView(false)
	crossRepo.IsCrossRepository = true
	otherBase := healthyView(false)
	otherBase.BaseRefName = "dev"
	otherBranch := healthyView(false)
	otherBranch.HeadRefName = "feat/other"

	tests := map[string]func(int) (string, error){
		"hold":            viewSeq(hold),
		"stopped":         viewSeq(stopped),
		"head moved":      viewSeq(moved),
		"closed":          viewSeq(closed),
		"Draft mismatch":  viewSeq(draft),
		"Draft unknown":   viewSeq(noDraft),
		"incomplete tags": viewSeq(many),
		"unnamed label":   viewSeq(unnamed),
		"cross repo":      viewSeq(crossRepo),
		"other base":      viewSeq(otherBase),
		"other branch":    viewSeq(otherBranch),
		"read error":      func(int) (string, error) { return "", errors.New("boom") },
		"malformed":       func(int) (string, error) { return "{", nil },
	}
	for name, view := range tests {
		t.Run(name, func(t *testing.T) {
			gh := createGH{create: lostCreate, view: view, lookup: func() (string, error) {
				return lookupResponse("me", false, exactNode()), nil
			}}.fake()
			url, err := publishReconcile(context.Background(), t, gh, func(o *publishOptions) { o.CoderProvider = "claude" })
			if url != "" || err == nil || err.Error() != "gh pr create: response lost" {
				t.Fatalf("publishPR = %q, %v; want the original create error", url, err)
			}
			if countCalls(gh.calls, "pr", "create") != 1 || countCalls(gh.calls, "pr", "view") != 1 || hasWrite(gh.calls) {
				t.Errorf("calls = %v, want one create, one guard read and no write", gh.calls)
			}
		})
	}
}

func TestPublishPRConfirmedArchivePRMustMatchItsMilestone(t *testing.T) {
	archiveOpts := func(o *publishOptions) {
		o.Branch, o.IssueNumber, o.Milestone = archiveTestBranch, 0, "release/4"
		o.Title, o.Body = "spec: archive", "archive body"
		o.Draft = true
	}
	archiveNode := func() lookupNode {
		n := exactNode()
		n.HeadRefName, n.Title, n.Body, n.IsDraft = archiveTestBranch, "spec: archive", "archive body", boolPtr(true)
		n.Milestone = &lookupMile{Title: "release/4", Number: 4}
		return n
	}
	view := func(milestone int) prView {
		v := healthyView(true)
		v.HeadRefName = archiveTestBranch
		v.Milestone = &viewMilestone{Number: milestone}
		return v
	}
	run := func(v prView) (string, *fakeRunner, error) {
		gh := createGH{create: lostCreate, view: viewSeq(v), lookup: func() (string, error) {
			return lookupResponse("me", false, archiveNode()), nil
		}}.fake()
		git := fakeGit(func() gitState { st := cleanState("1"); st.ref = "refs/heads/" + archiveTestBranch; return st }())
		pub := newTestPublisher(t, gh, git)
		pub.now = func() time.Time { return createReconcileStart }
		opts := createReconcileOpts()
		archiveOpts(&opts)
		url, err := pub.publishPR(context.Background(), opts)
		return url, gh, err
	}
	if url, gh, err := run(view(4)); err != nil || url != labelTestURL || len(gh.calls) != 3 {
		t.Fatalf("matching archive PR = %q, %v, calls %v", url, err, gh.calls)
	}
	if url, gh, err := run(view(5)); url != "" || err == nil || err.Error() != "gh pr create: response lost" || hasWrite(gh.calls) {
		t.Fatalf("mismatching archive PR = %q, %v, calls %v", url, err, gh.calls)
	}
	if url, _, err := run(view(0)); url != "" || err == nil {
		t.Fatalf("archive PR without milestone = %q, %v", url, err)
	}
}

func TestPublishPRCreateReconciliationHonorsCancellation(t *testing.T) {
	t.Run("canceled by the failing create", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		gh := createGH{
			create: lostCreate, onCreate: cancel,
			lookup: func() (string, error) { t.Error("lookup after cancellation"); return "", nil },
		}.fake()
		url, err := publishReconcile(ctx, t, gh, nil)
		if url != "" || err == nil || err.Error() != "gh pr create: response lost" {
			t.Fatalf("publishPR = %q, %v", url, err)
		}
		if len(gh.calls) != 1 {
			t.Errorf("calls = %v, want only the create", gh.calls)
		}
	})
	t.Run("canceled during the lookup", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		gh := createGH{
			create: lostCreate, afterFind: cancel,
			lookup: func() (string, error) { return lookupResponse("me", false, exactNode()), nil },
		}.fake()
		url, err := publishReconcile(ctx, t, gh, nil)
		if url != "" || err == nil || err.Error() != "gh pr create: response lost" {
			t.Fatalf("publishPR = %q, %v", url, err)
		}
		if countCalls(gh.calls, "pr", "view") != 0 || hasWrite(gh.calls) {
			t.Errorf("read or wrote after cancellation: %v", gh.calls)
		}
	})
}

func TestPublishPRCreateReconciliationFollowsPushOrder(t *testing.T) {
	// A failed push stops before create, so there is nothing to reconcile.
	st := cleanState("1")
	st.status = " M file.go"
	gh := createGH{create: lostCreate, lookup: func() (string, error) {
		t.Error("lookup without a create")
		return "", nil
	}}.fake()
	pub := newTestPublisher(t, gh, fakeGit(st))
	pub.now = func() time.Time { return createReconcileStart }
	if _, err := pub.publishPR(context.Background(), createReconcileOpts()); err == nil {
		t.Fatal("dirty checkout was published")
	}
	if len(gh.calls) != 0 {
		t.Errorf("gh calls = %v, want none", gh.calls)
	}
}
