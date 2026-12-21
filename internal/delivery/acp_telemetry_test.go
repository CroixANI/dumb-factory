package delivery

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/store"
)

// TestACPQuotaPeer is an offline stdio peer. Each slot reports a different
// cumulative input count, then hits a verified quota or ends without a verdict.
func TestACPQuotaPeer(t *testing.T) {
	n := os.Getenv("ACP_TEST_INPUT")
	if n == "" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	for _, response := range []string{
		`{"id":1,"result":{"protocolVersion":1}}`,
		`{"id":2,"result":{"sessionId":"s` + n + `","configOptions":[{"id":"mode","currentValue":"plan"}]}}`,
	} {
		if !scanner.Scan() {
			t.Fatal("missing ACP request")
		}
		fmt.Println(`{"jsonrpc":"2.0",` + response[1:])
	}
	if !scanner.Scan() {
		t.Fatal("missing prompt")
	}
	fmt.Printf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s%s","update":{"sessionUpdate":"usage_update","used":100,"usage":{"inputTokens":%s}}}}`+"\n", n, n)
	if os.Getenv("ACP_TEST_PROBE") == "" {
		fmt.Println(`{"jsonrpc":"2.0","id":3,"error":{"code":-32603,"message":"provider failure","data":{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"subject":"limit"}]}]}}}}`)
	} else {
		fmt.Println(`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"max_tokens","usage":{"inputTokens":7,"outputTokens":0}}}`)
	}
	for scanner.Scan() {
	}
	os.Exit(0)
}

func TestACPQuotaAttemptHistory(t *testing.T) {
	for _, once := range []bool{false, true} {
		t.Run(fmt.Sprintf("once=%t", once), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			env := startTeleEnv(t, 2, nil)
			clock := &firingClock{now: time.Now()}
			g := newProviderGate(nil, clock, once, "agy", discardLogger())
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(root, store.DirPerm); err != nil {
				t.Fatal(err)
			}
			ready := make(chan struct{}, 2)
			start := make(chan struct{})
			type slot struct {
				p     preparedReview
				ctx   context.Context
				scope store.AttemptScope
				tr    *runTrace
			}
			var slots []slot
			for i := 1; i <= 2; i++ {
				dir := t.TempDir()
				reviewFixture(t, dir)
				a := acpFixture(t, dir)
				a.issue.Number = i
				p, err := a.prepareACP(ctx)
				if err != nil {
					t.Fatal(err)
				}
				tr := env.tele.beginIssue(i, a.issue)
				scope := store.AttemptScope{
					Role: "reviewer", Repository: p.inventory.repo, Round: a.round, Issue: i,
					Run: tr.sum.RunID, Head: a.head, Base: p.inventory.base,
				}
				slots = append(slots, slot{p, withTrace(ctx, tr), scope, tr})
			}
			call := func(s slot, probe bool) error {
				_, err := s.p.reviewACP(s.ctx, g, root, s.scope, config.AgentConfig{}, func(ctx context.Context, _ acp.Attempt, _ ...string) (*exec.Cmd, error) {
					cmd := exec.Command(os.Args[0], "-test.run=^TestACPQuotaPeer$")
					cmd.Env = append(os.Environ(), fmt.Sprintf("ACP_TEST_INPUT=%d", s.scope.Issue), "GORACE=atexit_sleep_ms=0")
					if probe {
						cmd.Env = append(cmd.Env, "ACP_TEST_PROBE=1")
					} else {
						ready <- struct{}{}
						select {
						case <-start:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					}
					return cmd, nil
				})
				return err
			}
			done := make(chan error, 2)
			for _, s := range slots {
				go func(s slot) { done <- call(s, false) }(s)
			}
			for range slots {
				select {
				case <-ready:
				case err := <-done:
					t.Fatalf("slot failed before dispatch: %v", err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			close(start)
			for range slots {
				if err := <-done; err == nil {
					t.Fatal("quota produced a verdict")
				} else if _, ok := runner.AsQuotaError(err); !ok {
					t.Fatal(err)
				}
			}
			if err := call(slots[0], true); !errors.Is(err, errProviderPaused) {
				t.Fatalf("expected skipped retry, got %v", err)
			}
			if !once {
				waitCtx, stop := context.WithCancel(slots[1].ctx)
				wait := make(chan error, 1)
				go func() { wait <- g.waitAvailable(waitCtx, "agy") }()
				waitFor(t, "paused slot", func() bool { return clock.timerCount() > 0 })
				stop()
				if err := <-wait; !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				clock.advance(g.pauses.Status(runner.ProviderAntigravity).NextAttempt)
				unprepared := slots[0]
				unprepared.p.inventory = nil
				if err := call(unprepared, true); err == nil || err.Error() != "missing ACP inventory" {
					t.Fatalf("unprepared probe: %v", err)
				}
				if !g.pauses.Status(runner.ProviderAntigravity).Paused {
					t.Fatal("unprepared review cleared the quota pause")
				}
				if err := call(slots[0], true); err == nil || err.Error() != "incomplete ACP turn" {
					t.Fatalf("probe: %v", err)
				}
			} else {
				err := g.waitAvailable(slots[1].ctx, "agy")
				if !errors.Is(err, errProviderPaused) || !errors.Is(err, g.exhaustedErr(runner.ProviderAntigravity)) {
					t.Fatalf("single-run wait lost quota failure: %v", err)
				}
				if n := clock.timerCount(); n != 0 {
					t.Fatalf("single-run wait armed %d timers", n)
				}
			}
			for _, s := range slots {
				s.tr.finishIssue(ResultCanceled)
			}
			runs := env.runs()
			for i := 1; i <= 2; i++ {
				r := runForIssue(t, runs, i)
				want := 1
				if !once && i == 1 {
					want = 2
				}
				if len(r.Steps) != want {
					t.Fatalf("slot %d: %+v", i, r.Steps)
				}
				first := r.Steps[0]
				if first.Status != stepStatusQuota || first.Transport != "acp" || first.Round != 2 || first.Attempt != 1 || first.ACP == nil || len(first.ACP.SkillDigest) != 64 || first.ACP.PromptBytes != len(slots[i-1].p.prompt) || first.InputTokens == nil || *first.InputTokens != int64(i) || first.CostUSD != nil {
					t.Fatalf("first attempt: %+v", first)
				}
				if want == 2 {
					second := r.Steps[1]
					if second.Attempt != 2 || second.Round != first.Round || second.ACP.AttemptID == first.ACP.AttemptID || second.Status != stepStatusError {
						t.Fatalf("retry: %+v", second)
					}
				}
			}
			u := store.Aggregate(runs).Usage
			want := int64(3)
			if !once {
				want += 7
			}
			if u.InputTokens.Total == nil || *u.InputTokens.Total != want || u.CostUSD.Known() {
				t.Fatalf("aggregate: %+v", u)
			}
		})
	}
}
