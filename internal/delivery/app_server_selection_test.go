package delivery

import (
	"context"
	"encoding/json"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
)

func TestAppServerReviewerKeepsTheCoderTransport(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	wm, err := git.NewWorktreeManager(dir, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := wm.CloseWithoutPrune(); err != nil {
			t.Error(err)
		}
	})
	for _, tc := range []struct {
		name, raw    string
		reviewer     string
		wantCoderACP bool
	}{
		{"headless Codex coder", `{"repo":"o/r","coder":"codex","reviewer":{"provider":"codex","transport":"app-server"}}`, transportAppServer, false},
		{"headless Claude coder", `{"repo":"o/r","coder":{"provider":"claude"},"reviewer":{"binary":"/opt/codex","transport":"app-server"}}`, transportAppServer, false},
		{"ACP coder", `{"repo":"o/r","coder":{"provider":"agy","transport":"acp"},"reviewer":{"provider":"codex","transport":"app-server"}}`, transportAppServer, true},
		{"omitted reviewer transport", `{"repo":"o/r","coder":"codex","reviewer":{"provider":"codex"}}`, "headless", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg config.Config
			if err := json.Unmarshal([]byte(tc.raw), &cfg); err != nil {
				t.Fatal(err)
			}
			d := New(Options{Config: &cfg, Worktrees: wm, Logger: discardLogger()})
			session := d.worker.openIssueCoder(context.Background(), 1, dir)
			resume := d.worker.resumeStep(d.logger)
			if (session != nil) != tc.wantCoderACP || (resume.openIssueCoder != nil) != tc.wantCoderACP {
				t.Fatalf("issue or resumed fix selected the wrong coder transport")
			}
			loop := d.worker.newReviewLoop(&github.Issue{Number: 1}, taskPrompts{}, dir, rsBranch, rsPR, d.logger)
			if loop.reviewerCfg.EffectiveTransport() != tc.reviewer || resume.Config.Reviewer.EffectiveTransport() != tc.reviewer {
				t.Fatalf("issue or resumed review selected %q and %q, want %q", loop.reviewerCfg.EffectiveTransport(), resume.Config.Reviewer.EffectiveTransport(), tc.reviewer)
			}
			if loop.reviewAppServer == nil || resume.appServer == nil {
				t.Fatal("the issue review or resumed review has no App Server route")
			}
		})
	}
	var cfg config.Config
	if err := json.Unmarshal([]byte(`{"repo":"o/r","coder":{"provider":"codex","transport":"app-server"},"reviewer":{"provider":"codex","transport":"app-server"}}`), &cfg); err == nil {
		t.Fatal("accepted an App Server coder before coder selection is available")
	}
}
