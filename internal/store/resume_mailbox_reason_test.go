package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func (t *ResumeTicket) reasonPath() string {
	return filepath.Join(t.dir.path, resumeReasonFile(t.Request().ID))
}

func resolveWithReason(t *testing.T, r *resumeTest, ticket *ResumeTicket, want ResumeDisposition, reason ResumeReason) {
	t.Helper()
	admission := r.scan(t, 1)[0]
	if _, err := admission.Resolve(context.Background(), func() ResumeDisposition {
		admission.Reason = reason
		return want
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := ticket.Wait(context.Background()); got != want || err != nil {
		t.Fatalf("wait = %q, %v", got, err)
	}
}

func TestResumeMailboxCarriesTheReasonBesideAnUnchangedReply(t *testing.T) {
	reason := ResumeReason{Code: "handoff", Detail: "the hold label is not proven"}
	for _, want := range []ResumeDisposition{ResumeRefused, ResumeBusy} {
		r := newResumeTest(t)
		ticket := r.submit(t, 116)
		resolveWithReason(t, r, ticket, want, reason)
		if ticket.Reason() != reason {
			t.Fatalf("reason = %+v", ticket.Reason())
		}
		data, err := os.ReadFile(ticket.testPath("reply"))
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		for _, name := range strings.Fields("version repository generation id pr observed_sha deadline disposition") {
			delete(fields, name)
		}
		if len(fields) != 0 {
			t.Fatalf("an older client would reject the reply because of %v", fields)
		}
	}
}

func TestResumeMailboxReplyWithoutReason(t *testing.T) {
	r := newResumeTest(t)
	ticket := r.submit(t, 116)
	resolveWithReason(t, r, ticket, ResumeRefused, ResumeReason{})
	if _, err := os.Lstat(ticket.reasonPath()); !errors.Is(err, os.ErrNotExist) || ticket.Reason() != (ResumeReason{}) {
		t.Fatalf("reason = %+v, %v", ticket.Reason(), err)
	}

	accepted := r.submit(t, 117)
	resolveWithReason(t, r, accepted, ResumeAccepted, ResumeReason{Code: "busy"})
	if _, err := os.Lstat(accepted.reasonPath()); !errors.Is(err, os.ErrNotExist) || accepted.Reason() != (ResumeReason{}) {
		t.Fatalf("an accepted request has a reason: %+v, %v", accepted.Reason(), err)
	}
}

func TestResumeMailboxIgnoresAnUnusableReason(t *testing.T) {
	for name, content := range map[string]string{
		"foreign request": `{"version":1,"generation":"g","id":"other","code":"handoff","detail":"x"}`,
		"malformed":       `{"code":`,
		"oversized":       `{"detail":"` + strings.Repeat("x", maxResumeJSON) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newResumeTest(t)
			ticket := r.submit(t, 116)
			if err := os.WriteFile(ticket.reasonPath(), []byte(content), FilePerm); err != nil {
				t.Fatal(err)
			}
			resolveWithReason(t, r, ticket, ResumeRefused, ResumeReason{Code: "handoff", Detail: "x"})
			if ticket.Reason() != (ResumeReason{}) {
				t.Fatalf("reason = %+v", ticket.Reason())
			}
		})
	}
}

func TestResumeMailboxShortensLongDetails(t *testing.T) {
	for name, detail := range map[string]string{
		"text":        strings.Repeat("long ", 1000),
		"multibyte":   strings.Repeat("ж", 2000),
		"escaped":     strings.Repeat("<", 2000),
		"broken text": "bad \xff " + strings.Repeat("x", 2000),
	} {
		t.Run(name, func(t *testing.T) {
			r := newResumeTest(t)
			ticket := r.submit(t, 116)
			resolveWithReason(t, r, ticket, ResumeRefused, ResumeReason{Code: "handoff", Detail: detail})
			got := ticket.Reason()
			info, err := os.Lstat(ticket.reasonPath())
			if err != nil || info.Size() > maxResumeJSON || info.Size() < maxResumeJSON/2 {
				t.Fatalf("reason file = %v, %v", info, err)
			}
			if got.Code != "handoff" || !strings.HasSuffix(got.Detail, "…") || !utf8.ValidString(got.Detail) {
				t.Fatalf("reason = %+v", got)
			}
		})
	}
}

func TestResumeMailboxReapsReasons(t *testing.T) {
	r := newResumeTest(t)
	ticket := r.submit(t, 116)
	resolveWithReason(t, r, ticket, ResumeRefused, ResumeReason{Code: "handoff", Detail: "x"})
	old := r.now
	r.now = old.Add(ResumeRequestTimeout)
	r.scan(t, 0)
	if _, err := os.Lstat(ticket.reasonPath()); err != nil {
		t.Fatalf("a fresh reason was removed: %v", err)
	}
	r.now = old.Add(ResumeRequestTimeout + resumeGrace + time.Minute)
	r.scan(t, 0)
	if _, err := os.Lstat(ticket.reasonPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an expired reason was kept: %v", err)
	}
}
