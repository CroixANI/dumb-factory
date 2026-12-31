package factory

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

func TestResumeRefusalIsLoggedWhenItsReplyIsLost(t *testing.T) {
	f := newResumePoolTest(t, 1)
	var log bytes.Buffer
	f.p.Logger = slog.New(slog.NewTextHandler(&log, nil))
	resolved := make(chan struct{})
	f.p.Resume.Prepare = func(_ context.Context, req store.ResumeRequest) (ResumeWork, error) {
		defer close(resolved)
		reply := filepath.Join(filepath.Dir(f.p.Resume.Owner.Path()), "resume-mailbox", "reply-"+req.ID+".json")
		return ResumeWork{Refusal: store.ResumeReason{Code: "handoff", Detail: "not proven"}}, errors.Join(errors.New("refused"), os.Mkdir(reply, 0o700))
	}
	started := make(chan struct{})
	f.p.FetchClaims = func(context.Context) ([]github.OpenPRClaim, error) {
		close(started)
		return nil, nil
	}
	done := f.start(t)
	waitDone(t, started)
	ticket := f.submit(t, 116)
	waitDone(t, resolved)
	reason := filepath.Join(filepath.Dir(f.p.Resume.Owner.Path()), "resume-mailbox", "reply-reason-"+ticket.Request().ID+".json")
	for f.ctx.Err() == nil {
		if _, err := os.Lstat(reason); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.stop()
	waitDone(t, done)
	for _, want := range []string{"disposition=refused reason=handoff", `detail="not proven" err=`} {
		if !strings.Contains(log.String(), want) {
			t.Fatalf("log lacks %q: %s", want, &log)
		}
	}
}

func TestResumeRefusalReachesTheClientAndTheLog(t *testing.T) {
	for _, tc := range []struct {
		name   string
		watch  bool
		work   ResumeWork
		err    error
		reply  store.ResumeDisposition
		reason store.ResumeReason
	}{
		{"refused", false, ResumeWork{Refusal: store.ResumeReason{Code: "handoff", Detail: "the hold label is not proven"}}, errors.New("refused"),
			store.ResumeRefused, store.ResumeReason{Code: "handoff", Detail: "the hold label is not proven"}},
		{"failed read", false, ResumeWork{}, errors.New("GitHub is unavailable"),
			store.ResumeRefused, store.ResumeReason{Code: "operational-failure", Detail: "GitHub is unavailable"}},
		{"busy", true, ResumeWork{}, nil,
			store.ResumeBusy, store.ResumeReason{Code: "busy", Detail: "the factory already works on this pull request"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResumePoolTest(t, 1)
			var log bytes.Buffer
			f.p.Logger = slog.New(slog.NewTextHandler(&log, nil))
			f.p.Resume.Watched = func(store.ResumeRequest) bool { return tc.watch }
			f.p.Resume.Prepare = func(context.Context, store.ResumeRequest) (ResumeWork, error) { return tc.work, tc.err }
			started := make(chan struct{})
			f.p.FetchClaims = func(context.Context) ([]github.OpenPRClaim, error) {
				close(started)
				return nil, nil
			}
			done := f.start(t)
			waitDone(t, started)
			ticket := f.submit(t, 116)
			wantResumeReply(f.ctx, t, ticket, tc.reply)
			if ticket.Reason() != tc.reason {
				t.Fatalf("reason = %+v, want %+v", ticket.Reason(), tc.reason)
			}
			f.stop()
			waitDone(t, done)
			for _, want := range []string{"resume admission ended", "disposition=" + string(tc.reply), "reason=" + tc.reason.Code, `detail="` + tc.reason.Detail + `"`} {
				if !strings.Contains(log.String(), want) {
					t.Fatalf("log lacks %q: %s", want, &log)
				}
			}
		})
	}
}
