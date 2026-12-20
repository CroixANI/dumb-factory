package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const mailboxSHA = "abcdef0123456789abcdef0123456789abcdef01"

type resumeTest struct {
	root  string
	now   time.Time
	lock  *RepoLock
	owner *ResumeMailbox
}

func newResumeTest(t *testing.T) *resumeTest {
	t.Helper()
	r := &resumeTest{root: t.TempDir(), now: time.Now().UTC().Truncate(time.Millisecond)}
	r.start(t)
	return r
}

func (r *resumeTest) start(t *testing.T) {
	t.Helper()
	lock, err := AcquireRepoLock(r.root, "Owner", "Repo")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Release(); err != nil {
			t.Error(err)
		}
	})
	r.lock = lock
	r.owner, err = lock.StartResumeMailbox()
	if err != nil {
		t.Fatal(err)
	}
	r.owner.now = r.clock
}

func (r *resumeTest) clock() time.Time { return r.now }

func (r *resumeTest) submit(t *testing.T, pr int) *ResumeTicket {
	t.Helper()
	ticket, err := submitResume(context.Background(), r.root, "OWNER", "REPO", pr, mailboxSHA, r.clock)
	if err != nil {
		t.Fatal(err)
	}
	return ticket
}

func (r *resumeTest) scan(t *testing.T, count int) []*ResumeAdmission {
	t.Helper()
	batch, err := r.owner.Scan(context.Background())
	if err != nil || len(batch) != count {
		t.Fatalf("scan returned %d requests and error %v, want %d requests", len(batch), err, count)
	}
	return batch
}

func (t *ResumeTicket) testPath(kind string) string {
	return filepath.Join(t.dir.path, kind+"-"+t.Request().ID+".json")
}

func TestResumeMailboxAdmission(t *testing.T) {
	ctx := context.Background()
	r := newResumeTest(t)
	if _, err := r.lock.StartResumeMailbox(); err == nil {
		t.Fatal("started a second accepting mailbox")
	}

	for _, want := range []ResumeDisposition{ResumeAccepted, ResumeBusy, ResumeRefused} {
		t.Run(string(want), func(t *testing.T) {
			ticket := r.submit(t, 116)
			admission := r.scan(t, 1)[0]
			if req := admission.Request(); req != ticket.Request() || req.Repository != "owner/repo" ||
				req.PR != 116 || req.ObservedSHA != mailboxSHA || req.Deadline.Sub(r.now) != ResumeRequestTimeout {
				t.Fatalf("request = %+v", req)
			}
			r.scan(t, 0)
			reserved := false
			decision, err := admission.Resolve(ctx, func() ResumeDisposition {
				reserved = want == ResumeAccepted
				if _, err := os.Lstat(ticket.testPath("reply")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("reply appeared before reservation: %v", err)
				}
				return want
			})
			if decision != want || err != nil || reserved != (want == ResumeAccepted) {
				t.Fatalf("resolve = %q, %v, reserved = %t", decision, err, reserved)
			}
			if got, err := ticket.Wait(ctx); got != want || err != nil {
				t.Fatalf("wait = %q, %v", got, err)
			}
			copyOfAdmission := *admission
			if _, err := copyOfAdmission.Resolve(ctx, unexpectedReserve(t)); err == nil {
				t.Fatal("resolved the same request twice")
			}
			r.scan(t, 0)
		})
	}
}

func TestResumeMailboxExpiresAtReservationAndReapsAfterGrace(t *testing.T) {
	ctx := context.Background()
	r := newResumeTest(t)
	accepted := r.submit(t, 116)
	if _, err := r.scan(t, 1)[0].Resolve(ctx, func() ResumeDisposition { return ResumeAccepted }); err != nil {
		t.Fatal(err)
	}
	pending := r.submit(t, 117)
	admission := r.scan(t, 1)[0]
	unclaimed := r.submit(t, 118)
	r.now = admission.Request().Deadline

	if _, err := admission.Resolve(ctx, unexpectedReserve(t)); !errors.Is(err, ErrResumeExpired) {
		t.Fatalf("reservation at deadline: %v", err)
	}
	if _, err := pending.Wait(ctx); !errors.Is(err, ErrResumeUnconfirmed) || !errors.Is(err, ErrResumeExpired) {
		t.Fatalf("wait at deadline: %v", err)
	}
	if _, err := accepted.Wait(ctx); !errors.Is(err, ErrResumeUnconfirmed) {
		t.Fatalf("accepted a reply at the deadline: %v", err)
	}
	r.scan(t, 0)
	for _, name := range []string{accepted.testPath("reply"), pending.testPath("request"), unclaimed.testPath("request")} {
		if _, err := os.Stat(name); err != nil {
			t.Fatalf("removed %s before grace: %v", filepath.Base(name), err)
		}
	}
	temporary := filepath.Join(r.owner.dir.path, ".owner.json.tmp-interrupted")
	if err := os.WriteFile(temporary, []byte("partial"), FilePerm); err != nil {
		t.Fatal(err)
	}
	originalTime := r.now.Add(-ResumeRequestTimeout)
	if err := os.Chtimes(temporary, originalTime, originalTime); err != nil {
		t.Fatal(err)
	}
	r.now = r.now.Add(resumeGrace)
	r.scan(t, 0)
	for _, name := range []string{accepted.testPath("request"), accepted.testPath("reply"), pending.testPath("request"), unclaimed.testPath("request"), temporary} {
		if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("did not reap %s: %v", filepath.Base(name), err)
		}
	}

	// Restoring the old request after cleanup and rewinding the clock cannot
	// make it live again. Changing its deadline cannot renew this ID.
	r.now = originalTime
	req := accepted.Request()
	writeResumeTestJSON(t, accepted.testPath("request"), req)
	r.scan(t, 0)
	r.now = req.Deadline.Add(resumeGrace)
	req.Deadline = r.now.Add(ResumeRequestTimeout)
	writeResumeTestJSON(t, accepted.testPath("request"), req)
	r.scan(t, 0)
}

func TestResumeMailboxLostReplyDoesNotReplay(t *testing.T) {
	ctx := context.Background()
	r := newResumeTest(t)
	ticket := r.submit(t, 116)
	admission := r.scan(t, 1)[0]
	if err := os.Mkdir(ticket.testPath("reply"), DirPerm); err != nil {
		t.Fatal(err)
	}
	got, err := admission.Resolve(ctx, func() ResumeDisposition { return ResumeAccepted })
	if got != ResumeAccepted || !errors.Is(err, errUnsafeResumePath) {
		t.Fatalf("reservation with failed reply = %q, %v", got, err)
	}
	if err := os.Remove(ticket.testPath("reply")); err != nil {
		t.Fatal(err)
	}
	r.scan(t, 0)
	r.now = ticket.Request().Deadline
	if _, err := ticket.Wait(ctx); !errors.Is(err, ErrResumeUnconfirmed) {
		t.Fatalf("missing reply: %v", err)
	}
	if _, err := admission.Resolve(ctx, unexpectedReserve(t)); err == nil {
		t.Fatal("retried the reservation after a failed reply")
	}
}

func TestResumeMailboxOwnerTurnover(t *testing.T) {
	ctx := context.Background()
	r := newResumeTest(t)
	queued := r.submit(t, 116)
	claimed := r.scan(t, 1)[0]
	unscanned := r.submit(t, 117)
	old := r.owner

	// Simulate process death: release the OS lock without withdrawing the marker.
	if err := r.lock.Release(); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Scan(ctx); !errors.Is(err, ErrRepoNotOwned) {
		t.Fatalf("old owner's scan: %v", err)
	}
	if _, err := claimed.Resolve(ctx, unexpectedReserve(t)); !errors.Is(err, ErrRepoNotOwned) {
		t.Fatalf("old owner's resolution: %v", err)
	}
	stale := r.submit(t, 118)
	r.start(t)
	fresh := r.submit(t, 119)
	for _, ticket := range []*ResumeTicket{queued, unscanned, stale} {
		if ticket.Request().Generation == fresh.Request().Generation {
			t.Fatal("reused old generation")
		}
	}
	admission := r.scan(t, 1)[0]
	if admission.Request() != fresh.Request() {
		t.Fatal("accepted a stale generation")
	}
	if err := old.Close(); !errors.Is(err, ErrRepoNotOwned) {
		t.Fatalf("old owner withdrawal: %v", err)
	}
	if _, err := admission.Resolve(ctx, func() ResumeDisposition { return ResumeAccepted }); err != nil {
		t.Fatal(err)
	}
	if got, err := fresh.Wait(ctx); got != ResumeAccepted || err != nil {
		t.Fatalf("new owner reply = %q, %v", got, err)
	}
	if err := r.owner.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := SubmitResume(ctx, r.root, "owner", "repo", 119, mailboxSHA); !errors.Is(err, ErrResumeUnavailable) {
		t.Fatalf("submission after close: %v", err)
	}
	if got, err := fresh.Wait(ctx); got != ResumeAccepted || err != nil {
		t.Fatalf("reply after clean shutdown = %q, %v", got, err)
	}
}

func TestResumeMailboxCancellationAndClose(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	r := newResumeTest(t)
	first := r.submit(t, 116)
	claimed := r.scan(t, 1)[0]
	cancel()
	if _, err := first.Wait(ctx); !errors.Is(err, ErrResumeUnconfirmed) || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled wait: %v", err)
	}
	if _, err := claimed.Resolve(ctx, unexpectedReserve(t)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled reservation: %v", err)
	}
	if _, err := SubmitResume(ctx, r.root, "owner", "repo", 116, mailboxSHA); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled submit: %v", err)
	}
	r.submit(t, 117)
	if _, err := r.owner.Scan(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled scan: %v", err)
	}
	claimed = r.scan(t, 1)[0]
	if err := r.owner.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := claimed.Resolve(context.Background(), unexpectedReserve(t)); !errors.Is(err, ErrResumeUnavailable) {
		t.Fatalf("reservation after close: %v", err)
	}
	if _, err := r.owner.Scan(context.Background()); !errors.Is(err, ErrResumeUnavailable) {
		t.Fatalf("scan after close: %v", err)
	}
	next, err := r.lock.StartResumeMailbox()
	if err != nil {
		t.Fatal(err)
	}
	if next.owner.Generation == r.owner.owner.Generation {
		t.Fatal("reopening reused the previous generation")
	}
	if err := r.owner.Close(); err != nil {
		t.Fatal(err)
	}
	r.owner = next
	r.owner.now = r.clock
	r.scan(t, 0)
}

func TestResumeMailboxRejectsMalformedRequests(t *testing.T) {
	for name, replace := range map[string]func(string) string{
		"unknown":     func(s string) string { return s[:len(s)-1] + `,"command":"run"}` },
		"duplicate":   func(s string) string { return s[:len(s)-1] + `,"pr":116}` },
		"case folded": func(s string) string { return strings.Replace(s, `"pr"`, `"PR"`, 1) },
		"trailing":    func(s string) string { return s + "{}" },
		"truncated":   func(s string) string { return s[:len(s)-1] },
		"null":        func(s string) string { return strings.Replace(s, `"pr":116`, `"pr":null`, 1) },
		"missing":     func(s string) string { return strings.Replace(s, `"pr":116,`, "", 1) },
		"large":       func(s string) string { return s + strings.Repeat(" ", maxResumeJSON) },
		"version":     func(s string) string { return strings.Replace(s, `"version":1`, `"version":2`, 1) },
		"repository":  func(s string) string { return strings.Replace(s, "owner/repo", "owner/other", 1) },
		"pr":          func(s string) string { return strings.Replace(s, `"pr":116`, `"pr":0`, 1) },
		"sha":         func(s string) string { return strings.Replace(s, mailboxSHA, "abcdef0", 1) },
		"filename":    func(s string) string { return strings.Replace(s, `"id":"`, `"id":"../`, 1) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newResumeTest(t)
			ticket := r.submit(t, 116)
			data, err := json.Marshal(ticket.Request())
			if err != nil {
				t.Fatal(err)
			}
			if err := WriteFileAtomic(ticket.testPath("request"), []byte(replace(string(data)))); err != nil {
				t.Fatal(err)
			}
			r.scan(t, 0)
		})
	}

	r := newResumeTest(t)
	r.now = r.now.Add(5 * time.Minute)
	future := r.submit(t, 116)
	r.now = r.now.Add(-5 * time.Minute)
	r.scan(t, 0)
	r.now = future.Request().Deadline.Add(-time.Second)
	r.scan(t, 0)
}

func TestResumeMailboxIgnoresMismatchedReplies(t *testing.T) {
	for name, change := range map[string]func(*resumeReply){
		"id":          func(r *resumeReply) { r.ID += "0" },
		"version":     func(r *resumeReply) { r.Version++ },
		"generation":  func(r *resumeReply) { r.Generation = strings.Repeat("0", 32) },
		"repository":  func(r *resumeReply) { r.Repository = "owner/other" },
		"pr":          func(r *resumeReply) { r.PR++ },
		"sha":         func(r *resumeReply) { r.ObservedSHA = strings.Repeat("0", 40) },
		"deadline":    func(r *resumeReply) { r.Deadline = r.Deadline.Add(time.Second) },
		"disposition": func(r *resumeReply) { r.Disposition = "unknown" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newResumeTest(t)
			ticket := r.submit(t, 116)
			reply := resumeReply{ResumeRequest: ticket.Request(), Disposition: ResumeAccepted}
			change(&reply)
			writeResumeTestJSON(t, ticket.testPath("reply"), reply)
			polls := 0
			ticket.now = func() time.Time {
				polls++
				if polls <= 2 {
					return r.now
				}
				return ticket.Request().Deadline
			}
			if got, err := ticket.Wait(context.Background()); got != "" || !errors.Is(err, ErrResumeUnconfirmed) {
				t.Fatalf("mismatched reply = %q, %v", got, err)
			}
		})
	}
}

func TestResumeMailboxConcurrentClients(t *testing.T) {
	const clients = resumeScanBatch + 5
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r := newResumeTest(t)
	var submitted sync.WaitGroup
	var waiting sync.WaitGroup
	tickets := make(chan *ResumeTicket, clients)
	for i := 1; i <= clients; i++ {
		submitted.Add(1)
		waiting.Add(1)
		go func(pr int) {
			defer waiting.Done()
			ticket, err := submitResume(ctx, r.root, "owner", "repo", pr, mailboxSHA, r.clock)
			if err != nil {
				t.Error(err)
				submitted.Done()
				return
			}
			tickets <- ticket
			submitted.Done()
			want := ResumeBusy
			if pr%2 == 0 {
				want = ResumeAccepted
			}
			if got, err := ticket.Wait(ctx); got != want || err != nil {
				t.Errorf("PR %d wait = %q, %v, want %q", pr, got, err, want)
			}
		}(i)
	}
	defer func() { cancel(); waiting.Wait() }()
	submitted.Wait()
	close(tickets)
	ids := make(map[string]bool)
	for ticket := range tickets {
		id := ticket.Request().ID
		if ids[id] {
			t.Fatalf("duplicate request ID %s", id)
		}
		ids[id] = true
	}

	batch := r.scan(t, resumeScanBatch)
	batch = append(batch, r.scan(t, clients-resumeScanBatch)...)
	r.scan(t, 0)
	for _, admission := range batch {
		if _, err := admission.Resolve(ctx, func() ResumeDisposition {
			if admission.Request().PR%2 == 0 {
				return ResumeAccepted
			}
			return ResumeBusy
		}); err != nil {
			t.Fatal(err)
		}
	}
	waiting.Wait()
}

func TestResumeMailboxPrivatePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	r := newResumeTest(t)
	ticket := r.submit(t, 116)
	if _, err := r.scan(t, 1)[0].Resolve(context.Background(), func() ResumeDisposition { return ResumeRefused }); err != nil {
		t.Fatal(err)
	}
	for path, mode := range map[string]os.FileMode{
		r.owner.dir.path: DirPerm,
		filepath.Join(r.owner.dir.path, resumeOwnerFile): FilePerm,
		ticket.testPath("request"):                       FilePerm,
		ticket.testPath("reply"):                         FilePerm,
	} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != mode {
			t.Errorf("%s permissions %o, want %o", filepath.Base(path), fi.Mode().Perm(), mode)
		}
	}
	insecure := r.submit(t, 117)
	if err := os.Chmod(insecure.testPath("request"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.scan(t, 0)
}

func TestResumeMailboxRejectsUnsafePaths(t *testing.T) {
	ctx := context.Background()
	t.Run("symlinked directory", func(t *testing.T) {
		root := t.TempDir()
		lock, err := AcquireRepoLock(root, "owner", "repo")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = lock.Release() })
		target := t.TempDir()
		symlinkResumeTest(t, target, filepath.Join(filepath.Dir(lock.Path()), resumeMailboxDir))
		if _, err := lock.StartResumeMailbox(); !errors.Is(err, errUnsafeResumePath) {
			t.Fatalf("owner followed a mailbox link: %v", err)
		}
		if _, err := SubmitResume(ctx, root, "owner", "repo", 116, mailboxSHA); !errors.Is(err, errUnsafeResumePath) {
			t.Fatalf("client followed a mailbox link: %v", err)
		}
	})
	t.Run("symlinked state component", func(t *testing.T) {
		r := newResumeTest(t)
		path := filepath.Join(r.root, AppDirName)
		moved := path + "-moved"
		if err := os.Rename(path, moved); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("cannot move an open lock on Windows: %v", err)
			}
			t.Fatal(err)
		}
		symlinkResumeTest(t, moved, path)
		if _, err := r.owner.Scan(ctx); !errors.Is(err, errUnsafeResumePath) {
			t.Fatalf("owner followed a linked state component: %v", err)
		}
		if _, err := SubmitResume(ctx, r.root, "owner", "repo", 116, mailboxSHA); !errors.Is(err, errUnsafeResumePath) {
			t.Fatalf("client followed a linked state component: %v", err)
		}
	})
	t.Run("request and reply symlinks", func(t *testing.T) {
		r := newResumeTest(t)
		ticket := r.submit(t, 116)
		target := filepath.Join(t.TempDir(), "target.json")
		if err := os.Rename(ticket.testPath("request"), target); err != nil {
			t.Fatal(err)
		}
		symlinkResumeTest(t, target, ticket.testPath("request"))
		r.scan(t, 0)
		if err := os.Remove(ticket.testPath("request")); err != nil {
			t.Fatal(err)
		}
		writeResumeTestJSON(t, ticket.testPath("request"), ticket.Request())
		admission := r.scan(t, 1)[0]
		writeResumeTestJSON(t, target, resumeReply{ResumeRequest: ticket.Request(), Disposition: ResumeBusy})
		symlinkResumeTest(t, target, ticket.testPath("reply"))
		decision, err := admission.Resolve(ctx, func() ResumeDisposition { return ResumeRefused })
		if decision != ResumeRefused || !errors.Is(err, errUnsafeResumePath) {
			t.Fatalf("owner wrote through a reply link: %q, %v", decision, err)
		}
		data, err := os.ReadFile(target)
		if err != nil || !bytes.Contains(data, []byte(`"busy"`)) {
			t.Fatalf("reply link target changed: %v", err)
		}
		polls := 0
		ticket.now = func() time.Time {
			polls++
			if polls <= 2 {
				return r.now
			}
			return ticket.Request().Deadline
		}
		if got, err := ticket.Wait(ctx); got != "" || !errors.Is(err, ErrResumeUnconfirmed) {
			t.Fatalf("client used a symlinked reply: %q, %v", got, err)
		}
	})
	t.Run("symlinked owner marker", func(t *testing.T) {
		r := newResumeTest(t)
		marker := filepath.Join(r.owner.dir.path, resumeOwnerFile)
		target := filepath.Join(t.TempDir(), "marker.json")
		if err := os.Rename(marker, target); err != nil {
			t.Fatal(err)
		}
		symlinkResumeTest(t, target, marker)
		if _, err := SubmitResume(ctx, r.root, "owner", "repo", 116, mailboxSHA); !errors.Is(err, errUnsafeResumePath) {
			t.Fatalf("client followed owner marker link: %v", err)
		}
		if err := r.owner.Close(); !errors.Is(err, errUnsafeResumePath) {
			t.Fatalf("owner withdrew a symlinked marker: %v", err)
		}
		if _, err := r.lock.StartResumeMailbox(); !errors.Is(err, errUnsafeResumePath) {
			t.Fatalf("owner overwrote a symlinked marker: %v", err)
		}
	})
}

func unexpectedReserve(t *testing.T) func() ResumeDisposition {
	t.Helper()
	return func() ResumeDisposition {
		t.Error("reservation must not be called")
		return ResumeAccepted
	}
}

func writeResumeTestJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(path, data); err != nil {
		t.Fatal(err)
	}
}

func symlinkResumeTest(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
}
