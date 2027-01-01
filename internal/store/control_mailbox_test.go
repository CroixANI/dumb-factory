package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

type controlTest struct {
	root string
	now  time.Time
}

func newControlTest(t *testing.T) *controlTest {
	return &controlTest{root: t.TempDir(), now: time.Now().UTC().Truncate(time.Millisecond)}
}

func controlTestAgents(model string) ControlAgents {
	return ControlAgents{Coder: ControlRole{
		Enabled: true, Provider: "claude", Binary: "/opt/claude", Transport: "headless", Model: model, Effort: "high",
	}}
}

func (c *controlTest) start(t *testing.T, repo, model string) (*RepoLock, *ControlMailbox) {
	t.Helper()
	lock := mustAcquire(t, c.root, "Owner", repo)
	m, err := lock.StartControlMailbox(controlTestAgents(model))
	if err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return c.now }
	return lock, m
}

func (c *controlTest) submit(t *testing.T, repo, role string) *ControlTicket {
	t.Helper()
	model := "opus"
	command := ControlCommand{Name: ControlSwitch, Role: role, Change: &ControlChange{Model: &model}}
	ticket, err := submitControl(context.Background(), c.root, "OWNER", repo, command, func() time.Time { return c.now })
	if err != nil {
		t.Fatal(err)
	}
	return ticket
}

func (c *controlTest) poll(t *testing.T, m *ControlMailbox, result ControlResult) []ControlRequest {
	t.Helper()
	var handled []ControlRequest
	if err := m.Poll(context.Background(), func(_ context.Context, req ControlRequest) ControlResult {
		handled = append(handled, req)
		return result
	}); err != nil {
		t.Fatal(err)
	}
	return handled
}

func (c *controlTest) list(t *testing.T, want ...string) []LiveFactory {
	t.Helper()
	live, err := ListLiveFactories(c.root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, factory := range live {
		got = append(got, factory.Repository)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("live factories = %q, want %q", got, want)
	}
	return live
}

func (t *ControlTicket) path(kind string) string {
	return filepath.Join(t.dir.path, kind+"-"+t.request.ID+".json")
}

func TestControlMailboxTargetsOneOwner(t *testing.T) {
	c := newControlTest(t)
	c.list(t)
	_, first := c.start(t, "first", "sonnet")
	_, second := c.start(t, "second", "haiku")
	if live := c.list(t, "owner/first", "owner/second"); live[0].Coder.Model != "sonnet" || live[1].Coder.Model != "haiku" ||
		live[0].Coder.Binary != "/opt/claude" || live[0].Reviewer != (ControlRole{}) {
		t.Fatalf("published settings = %+v", live)
	}

	ticket := c.submit(t, "First", "coder")
	if handled := c.poll(t, second, ControlResult{Outcome: ControlApplied}); len(handled) != 0 {
		t.Fatalf("another owner handled %+v", handled)
	}
	agents := controlTestAgents("opus")
	agents.Coder.Temporary = true
	handled := c.poll(t, first, ControlResult{Outcome: ControlApplied, Agents: &agents})
	if len(handled) != 1 || handled[0].ID != ticket.request.ID || handled[0].Role != "coder" || *handled[0].Change.Model != "opus" ||
		handled[0].Change.Binary != nil {
		t.Fatalf("handled = %+v", handled)
	}
	if got, err := ticket.Wait(context.Background()); err != nil || got.Outcome != ControlApplied {
		t.Fatalf("wait = %+v, %v", got, err)
	}
	if live := c.list(t, "owner/first", "owner/second"); live[0].ControlAgents != agents || live[1].Coder.Model != "haiku" {
		t.Fatalf("settings after the change = %+v", live)
	}
	if handled := c.poll(t, first, ControlResult{Outcome: ControlApplied}); len(handled) != 0 {
		t.Fatalf("handled a request twice: %+v", handled)
	}
}

func TestControlMailboxIgnoresStoppedAndCrashedOwners(t *testing.T) {
	c := newControlTest(t)
	lock, m := c.start(t, "repo", "sonnet")
	stale := c.submit(t, "repo", "coder")
	marker := filepath.Join(m.dir.path, resumeOwnerFile)
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the crash removed the record: %v", err)
	}
	c.list(t)
	if _, err := SubmitControl(context.Background(), c.root, "owner", "repo", ControlCommand{Name: ControlReload}); !errors.Is(err, ErrControlUnavailable) {
		t.Fatalf("submission to a crashed owner: %v", err)
	}

	bounded := mustAcquire(t, c.root, "owner", "repo")
	c.list(t)
	if err := bounded.Release(); err != nil {
		t.Fatal(err)
	}

	_, next := c.start(t, "repo", "opus")
	if handled := c.poll(t, next, ControlResult{Outcome: ControlApplied}); len(handled) != 0 {
		t.Fatalf("the new owner handled a request of the former one: %+v", handled)
	}
	c.list(t, "owner/repo")
	c.now = stale.request.Deadline
	if _, err := stale.Wait(context.Background()); !errors.Is(err, ErrControlUnconfirmed) {
		t.Fatalf("stale request = %v", err)
	}

	pending := c.submit(t, "repo", "coder")
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := pending.Wait(context.Background()); err != nil || got.Outcome != ControlRefused || !strings.Contains(got.Detail, "stopping") {
		t.Fatalf("request during shutdown = %+v, %v", got, err)
	}
	c.list(t)
	if err := next.Poll(context.Background(), nil); !errors.Is(err, ErrControlUnavailable) {
		t.Fatalf("poll after close: %v", err)
	}
}

func TestControlMailboxBoundsRequests(t *testing.T) {
	c := newControlTest(t)
	_, m := c.start(t, "repo", "sonnet")
	late := c.submit(t, "repo", "coder")
	c.now = late.request.Deadline
	if handled := c.poll(t, m, ControlResult{Outcome: ControlApplied}); len(handled) != 0 {
		t.Fatalf("handled a late request: %+v", handled)
	}
	if _, err := late.Wait(context.Background()); !errors.Is(err, ErrControlUnconfirmed) {
		t.Fatalf("late request = %v", err)
	}

	first := c.submit(t, "repo", "coder")
	c.now = c.now.Add(time.Second)
	second := c.submit(t, "repo", "reviewer")
	handled := c.poll(t, m, ControlResult{Outcome: ControlRefused, Detail: strings.Repeat("x\x00", maxControlDetail)})
	if len(handled) != 2 || handled[0].ID != first.request.ID || handled[1].ID != second.request.ID {
		t.Fatalf("handled out of order: %+v", handled)
	}
	if got, err := second.Wait(context.Background()); err != nil || len([]rune(got.Detail)) != maxControlDetail+1 {
		t.Fatalf("long detail = %d runes, %v", len([]rune(got.Detail)), err)
	}

	lost := c.submit(t, "repo", "coder")
	if err := os.Mkdir(lost.path("reply"), DirPerm); err != nil {
		t.Fatal(err)
	}
	agents := controlTestAgents("opus")
	err := m.Poll(context.Background(), func(context.Context, ControlRequest) ControlResult {
		return ControlResult{Outcome: ControlApplied, Agents: &agents}
	})
	if !errors.Is(err, errUnsafeControlPath) {
		t.Fatalf("failed reply = %v", err)
	}
	if live := c.list(t, "owner/repo"); live[0].ControlAgents != agents {
		t.Fatalf("settings after a lost reply = %+v", live)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := lost.Wait(ctx); !errors.Is(err, ErrControlUnconfirmed) {
		t.Fatalf("lost reply = %v", err)
	}
	if handled := c.poll(t, m, ControlResult{Outcome: ControlApplied}); len(handled) != 0 {
		t.Fatalf("replayed after a lost reply: %+v", handled)
	}

	c.now = c.now.Add(ControlRequestTimeout + resumeGrace)
	c.poll(t, m, ControlResult{})
	for _, path := range []string{first.path("request"), first.path("reply"), lost.path("request")} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s stayed after the grace period: %v", filepath.Base(path), err)
		}
	}
}

func TestControlMailboxRejectsMalformedRequests(t *testing.T) {
	for name, replace := range map[string]func(string) string{
		"unknown field":    func(s string) string { return s[:len(s)-1] + `,"config":"/tmp/other.json"}` },
		"unknown setting":  func(s string) string { return strings.Replace(s, `"model"`, `"skill"`, 1) },
		"repeated setting": func(s string) string { return strings.Replace(s, `{"model"`, `{"model":"a","model"`, 1) },
		"null setting":     func(s string) string { return strings.Replace(s, `"opus"`, `null`, 1) },
		"missing command":  func(s string) string { return strings.Replace(s, `"command":"switch",`, "", 1) },
		"version":          func(s string) string { return strings.Replace(s, `"version":1`, `"version":2`, 1) },
		"repository":       func(s string) string { return strings.Replace(s, "owner/repo", "owner/other", 1) },
		"identity":         func(s string) string { return strings.Replace(s, `"id":"`, `"id":"0`, 1) },
		"trailing":         func(s string) string { return s + "{}" },
		"large":            func(s string) string { return s + strings.Repeat(" ", maxControlJSON) },
	} {
		t.Run(name, func(t *testing.T) {
			c := newControlTest(t)
			_, m := c.start(t, "repo", "sonnet")
			ticket := c.submit(t, "repo", "coder")
			data, err := json.Marshal(ticket.request)
			if err != nil {
				t.Fatal(err)
			}
			changed := replace(string(data))
			if changed == string(data) {
				t.Fatal("the fixture did not change the request")
			}
			if err := WriteFileAtomic(ticket.path("request"), []byte(changed)); err != nil {
				t.Fatal(err)
			}
			if handled := c.poll(t, m, ControlResult{Outcome: ControlApplied}); len(handled) != 0 {
				t.Fatalf("handled %+v", handled)
			}
		})
	}
}

func TestControlMailboxRejectsForeignReplies(t *testing.T) {
	for name, change := range map[string]func(*controlReply){
		"id":         func(r *controlReply) { r.ID += "0" },
		"generation": func(r *controlReply) { r.Generation = strings.Repeat("0", 32) },
		"repository": func(r *controlReply) { r.Repository = "owner/other" },
		"outcome":    func(r *controlReply) { r.Outcome = "done" },
	} {
		t.Run(name, func(t *testing.T) {
			c := newControlTest(t)
			c.start(t, "repo", "sonnet")
			ticket := c.submit(t, "repo", "coder")
			req := ticket.request
			reply := controlReply{Version: req.Version, Generation: req.Generation, ID: req.ID, Repository: req.Repository, Outcome: ControlApplied}
			change(&reply)
			writeResumeTestJSON(t, ticket.path("reply"), reply)
			polls := 0
			ticket.now = func() time.Time {
				if polls++; polls <= 2 {
					return c.now
				}
				return req.Deadline
			}
			if got, err := ticket.Wait(context.Background()); !errors.Is(err, ErrControlUnconfirmed) {
				t.Fatalf("foreign reply = %+v, %v", got, err)
			}
		})
	}
}

func TestControlMailboxRefusesUnsafePaths(t *testing.T) {
	for _, name := range []string{resumeOwnerFile, controlLockFile} {
		t.Run(name, func(t *testing.T) {
			c := newControlTest(t)
			_, m := c.start(t, "repo", "sonnet")
			path := filepath.Join(m.dir.path, name)
			target := filepath.Join(t.TempDir(), name)
			if err := os.Rename(path, target); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("cannot move an open lock on Windows: %v", err)
				}
				t.Fatal(err)
			}
			symlinkResumeTest(t, target, path)
			if err := m.Poll(context.Background(), nil); !errors.Is(err, errUnsafeControlPath) {
				t.Errorf("owner followed a link: %v", err)
			}
			if live, err := ListLiveFactories(c.root); len(live) != 0 || !errors.Is(err, errUnsafeControlPath) {
				t.Errorf("list followed a link: %+v, %v", live, err)
			}
		})
	}
	if runtime.GOOS == "windows" {
		return
	}
	t.Run("open directory", func(t *testing.T) {
		c := newControlTest(t)
		_, m := c.start(t, "repo", "sonnet")
		for _, name := range []string{resumeOwnerFile, controlLockFile} {
			if info, err := os.Stat(filepath.Join(m.dir.path, name)); err != nil || info.Mode().Perm() != FilePerm {
				t.Errorf("%s = %v, %v", name, info, err)
			}
		}
		if err := os.Chmod(m.dir.path, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := SubmitControl(context.Background(), c.root, "owner", "repo", ControlCommand{Name: ControlReload}); !errors.Is(err, errUnsafeControlPath) {
			t.Errorf("submission to an open directory: %v", err)
		}
	})
}

func TestControlProbeNeverBlocksAnOwner(t *testing.T) {
	c := newControlTest(t)
	lock, m := c.start(t, "repo", "sonnet")
	path := filepath.Join(m.dir.path, controlLockFile)
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	probe, err := openResumeFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = probe.Close() })
	if err := lockFileShared(probe); err != nil {
		t.Fatal(err)
	}
	c.list(t)
	released := make(chan error, 1)
	go func() {
		time.Sleep(50 * time.Millisecond)
		released <- unlockFile(probe)
	}()
	c.start(t, "repo", "opus")
	if err := <-released; err != nil {
		t.Fatal(err)
	}
	c.list(t, "owner/repo")
}

func TestControlMailboxKeepsARequestPublishedDuringAScan(t *testing.T) {
	c := newControlTest(t)
	_, m := c.start(t, "repo", "sonnet")
	var ticket *ControlTicket
	m.now = func() time.Time {
		sampled := c.now
		if ticket == nil {
			c.now = c.now.Add(time.Millisecond)
			ticket = c.submit(t, "repo", "coder")
		}
		return sampled
	}
	handled := c.poll(t, m, ControlResult{Outcome: ControlApplied})
	handled = append(handled, c.poll(t, m, ControlResult{Outcome: ControlApplied})...)
	if len(handled) != 1 || handled[0].ID != ticket.request.ID {
		t.Fatalf("handled = %+v, want the request published during the scan once", handled)
	}
	if got, err := ticket.Wait(context.Background()); err != nil || got.Outcome != ControlApplied {
		t.Fatalf("wait = %+v, %v", got, err)
	}

	early := c.now
	c.now = c.now.Add(time.Millisecond)
	future := c.submit(t, "repo", "coder")
	c.now = early
	if handled := c.poll(t, m, ControlResult{Outcome: ControlApplied}); len(handled) != 0 {
		t.Fatalf("handled a deadline beyond the limit: %+v", handled)
	}
	if _, err := os.Stat(future.path("request")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a request beyond the limit stayed: %v", err)
	}
}
