package delivery

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/testcmd"
)

type deliveryGitPath struct {
	name string
	run  func(ctx context.Context, dir string) (string, error)
}

var deliveryGitPaths = []deliveryGitPath{
	{"acp", func(ctx context.Context, dir string) (string, error) { return acpGitOutput(ctx, dir, "status") }},
	{"agy", func(ctx context.Context, dir string) (string, error) { return agyReviewPrompt(ctx, dir, "Review", "") }},
}

func installDeliveryGit(t *testing.T, mode string) string {
	t.Helper()
	requireProcessTier(t)
	bin := t.TempDir()
	testcmd.Install(t, filepath.Join(bin, "git"), mode)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return bin
}

func TestDeliveryGitProcessGroupIgnoresTerminalInterrupt(t *testing.T) {
	requireProcessTier(t)
	testcmd.InForegroundGroup(t, func(interrupt func()) {
		for _, path := range deliveryGitPaths {
			bin := installDeliveryGit(t, "await-release")
			type result struct {
				out string
				err error
			}
			dir := t.TempDir()
			done := make(chan result, 1)
			go func() {
				out, err := path.run(context.Background(), dir)
				done <- result{out, err}
			}()
			testcmd.AwaitFile(t, filepath.Join(bin, "ready"))
			interrupt()
			testcmd.Write(filepath.Join(bin, "release"), "")
			if got := <-done; got.err != nil || !strings.Contains(got.out, "released") {
				t.Fatalf("%s: Git = %q, %v, want it to finish after the interrupt", path.name, got.out, got.err)
			}
		}
	})
}

func TestDeliveryGitProcessGroupEndsOnCancellation(t *testing.T) {
	for _, path := range deliveryGitPaths {
		t.Run(path.name, func(t *testing.T) {
			heartbeat := filepath.Join(installDeliveryGit(t, "parent-of-heartbeat"), "heartbeat")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			dir := t.TempDir()
			done := make(chan error, 1)
			go func() {
				_, err := path.run(ctx, dir)
				done <- err
			}()
			testcmd.AwaitHeartbeat(t, heartbeat)
			cancel()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("Git succeeded after cancellation")
				}
			case <-time.After(30 * time.Second):
				t.Fatal("Git kept running after cancellation")
			}
			testcmd.AssertHeartbeatStopped(t, heartbeat)
		})
	}
}
