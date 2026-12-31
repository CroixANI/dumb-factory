package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/delivery"
	"dumb-factory/internal/store"
)

func TestResumeWiringDeclinesUnconfiguredReviewInHeldRepository(t *testing.T) {
	root := t.TempDir()
	lock, err := store.AcquireRepoLock(root, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Release() }()
	tele := startTeleEnvAt(t, root, 1, nil)
	d := delivery.New(delivery.Options{
		Config: &config.Config{Repo: "o/r"}, Owner: "o", Repo: "r", Telemetry: tele.tele.recorder(),
	})
	opts := resumeOptions(lock, d, tele.logger)
	if opts.Owner != lock {
		t.Fatal("resume is not wired to the scheduler's repository lock")
	}
	work, err := opts.Prepare(context.Background(), store.ResumeRequest{
		Repository: "o/r", PR: 116, ObservedSHA: strings.Repeat("a", 40),
	})
	var refusal *delivery.ResumeRefusal
	if !errors.As(err, &refusal) || refusal.Code != delivery.ResumeRefusedReviewer || work.Run != nil ||
		work.Refusal != (store.ResumeReason{Code: "reviewer", Detail: "no reviewer is configured"}) {
		t.Fatalf("preflight = %+v, %v", work, err)
	}
	if len(tele.runs()) != 0 {
		t.Fatal("a refused request created a worker trace")
	}
}
