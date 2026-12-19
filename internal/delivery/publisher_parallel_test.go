package delivery

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// publisherCase is one independent publication: its own repository, branch,
// worktree and scripted fakes.
type publisherCase struct {
	name, repo, branch, workDir string
	number                      int
	hold                        string
	wantLabels                  []string

	gh, git *fakeRunner
	url     string
	err     error
}

func (c *publisherCase) prURL() string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", c.repo, c.number)
}

func (c *publisherCase) opts() publishOptions {
	return publishOptions{
		Repo: c.repo, WorkDir: c.workDir, Branch: c.branch, IssueNumber: c.number, Milestone: "m1",
		Title: "t", Body: "b", CoderProvider: "claude", CoderModel: "sonnet", CoderEffort: "high",
	}
}

// build scripts the fake git and gh of c. Both fakes are touched only by the
// goroutine that runs c, so any command that shows up in a call log of a
// different case is cross-talk between publishers. started and peer
// rendezvous at "pr create", so the two publications are provably in flight
// together before either reads or writes labels.
func (c *publisherCase) build(t *testing.T, started, peer chan struct{}) {
	st := cleanState("1")
	st.ref = "refs/heads/" + c.branch
	st.origin = "https://github.com/" + c.repo + ".git"
	c.git = fakeGit(st)

	view := healthyView(false)
	view.Number, view.URL, view.HeadRefName = c.number, c.prURL(), c.branch
	view.HeadRepository = viewRepo{Name: c.repo[strings.Index(c.repo, "/")+1:]}
	view.HeadOwner = viewOwner{Login: c.repo[:strings.Index(c.repo, "/")]}
	if c.hold != "" {
		view.Labels = []viewLabel{{Name: c.hold}}
	}
	c.gh = &fakeRunner{respond: func(args []string) (string, error) {
		switch {
		case hasArgs(args, "pr", "create"):
			close(started)
			select {
			case <-peer:
			case <-time.After(10 * time.Second):
				t.Errorf("%s: the other publication never started", c.name)
			}
			return c.prURL(), nil
		case hasArgs(args, "pr", "view"):
			return view.json()
		case hasArgs(args, "label", "list"):
			return "[]", nil
		}
		return "", nil
	}}
}

func (c *publisherCase) attached() []string {
	var out []string
	for _, call := range c.gh.calls {
		if hasArgs(call, "pr", "edit") {
			out = append(out, call[len(call)-1])
		}
	}
	return out
}

// TestPublishersDoNotShareDependencies publishes through two publishers at the
// same time. One PR is healthy and the other is held for a human, so any
// shared runner, snapshot or guard result would change an outcome or leak a
// command into the other publisher's fakes. Run it under -race.
func TestPublishersDoNotShareDependencies(t *testing.T) {
	cases := []*publisherCase{
		{
			name: "healthy", repo: "o/alpha", branch: "feat/a", workDir: "/work/alpha", number: 11,
			wantLabels: []string{"agent:claude", "model:sonnet", "effort:high"},
		},
		{
			name: "held", repo: "p/beta", branch: "feat/b", workDir: "/work/beta", number: 22,
			hold: needsHumanReviewLabel,
		},
	}
	started := []chan struct{}{make(chan struct{}), make(chan struct{})}
	for i, c := range cases {
		c.build(t, started[i], started[1-i])
	}

	var wg sync.WaitGroup
	for _, c := range cases {
		pub := newPublisher(c.git.runDir, c.gh.run)
		wg.Add(1)
		go func(c *publisherCase) {
			defer wg.Done()
			c.url, c.err = pub.publishPR(context.Background(), c.opts())
		}(c)
	}
	wg.Wait()

	for i, c := range cases {
		other := cases[1-i]
		if c.err != nil || c.url != c.prURL() {
			t.Errorf("%s: publish = %q, %v; want %q", c.name, c.url, c.err, c.prURL())
		}
		if got := c.attached(); fmt.Sprint(got) != fmt.Sprint(c.wantLabels) {
			t.Errorf("%s: attached labels = %v, want %v", c.name, got, c.wantLabels)
		}
		if n := len(pushCalls(c.git)); n != 1 {
			t.Errorf("%s: pushes = %d, want 1", c.name, n)
		}
		for _, call := range append(append([][]string(nil), c.gh.calls...), c.git.calls...) {
			joined := strings.Join(call, " ")
			for _, foreign := range []string{other.repo, other.branch, other.workDir, other.prURL()} {
				if strings.Contains(joined, foreign) {
					t.Errorf("%s: command %q mentions %q of the other publisher", c.name, joined, foreign)
				}
			}
		}
	}
	// A held PR is read once and denied; the healthy one is read before every
	// write, so the denial never spills over to it.
	if n := countCalls(cases[0].gh.calls, "pr", "view"); n != 3 {
		t.Errorf("healthy: PR reads = %d, want 3", n)
	}
	if n := countCalls(cases[1].gh.calls, "pr", "view"); n != 1 {
		t.Errorf("held: PR reads = %d, want 1", n)
	}
}
