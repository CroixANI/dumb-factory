package acp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func TestScopedReview(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, store.DirPerm); err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := fixture(dir)
	scope := store.AttemptScope{Repository: "owner/repo", Issue: 7, Run: "run-1", Role: "reviewer", Round: 2, Base: strings.Repeat("c", 40), Head: a.Head}
	seen := map[string]bool{}
	for _, mode := range []string{"quota", "missing", "invalid", "exit", "incomplete", "denied", "cleanup", "ok"} {
		t.Run(mode, func(t *testing.T) {
			var attemptDir string
			got, err := Review(context.Background(), root, scope, a, func(_ context.Context, turn Attempt, _ ...string) (*exec.Cmd, error) {
				server := turn.Server
				id := strings.TrimPrefix(server.Name, "review-")
				attemptDir = filepath.Join(root, "attempt-"+id)
				exe, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				want := []string{"mcp", "--repo", "owner/repo", "--issue", "7", "--run", "run-1", "--role", "reviewer", "--round", "2", "--base", scope.Base, "--head", a.Head, "--attempt", id, "--attempt-dir", attemptDir}
				if seen[id] || server.Command != exe || len(server.Env) != 0 || !slices.Equal(server.Args, want) {
					t.Fatalf("unexpected server %+v", server)
				}
				seen[id] = true
				peerMode := mode
				switch mode {
				case "quota":
				case "missing":
					peerMode = "ok"
				case "invalid":
					peerMode = "ok"
					if err := os.WriteFile(filepath.Join(attemptDir, "result.json"), []byte("{}"), 0600); err != nil {
						t.Fatal(err)
					}
				default:
					publish, err := store.OpenAttemptPublisher(attemptDir, id, scope)
					if err != nil {
						t.Fatal(err)
					}
					if err := publish(runner.Submission{Review: &runner.ReviewResult{Verdict: runner.VerdictRequestChanges, Summary: "typed", Comments: []runner.ReviewComment{}}}); err != nil {
						t.Fatal(err)
					}
					if mode == "cleanup" {
						peerMode = "ok"
						if err := os.WriteFile(filepath.Join(attemptDir, "unexpected"), nil, 0600); err != nil {
							t.Fatal(err)
						}
					}
				}
				raw, err := json.Marshal(server)
				if err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command(os.Args[0], "-test.run=^TestFakePeer$")
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "ACP_TEST_PEER="+peerMode, "ACP_TEST_SERVER="+string(raw), "GORACE=atexit_sleep_ms=0")
				return cmd, nil
			})
			if mode == "ok" {
				if err != nil || got == nil || got.Summary != "typed" {
					t.Fatalf("result %+v, %v", got, err)
				}
				t.Run("headless coder handles changes", func(t *testing.T) {
					if runtime.GOOS == "windows" {
						t.Skip("uses a POSIX shell stub")
					}
					bin := filepath.Join(t.TempDir(), "claude")
					const stub = `#!/bin/sh
case "$*" in *submit_review*|*--attempt-dir*|*--mcp*) exit 1 ;; esac
case "$*" in *--json-schema*) ;; *) exit 2 ;; esac
printf '%s\n' '{"type":"result","structured_output":{"status":"success","prUrl":null,"summary":"fixed"}}'
`
					if err := os.WriteFile(bin, []byte(stub), 0700); err != nil {
						t.Fatal(err)
					}
					coder := runner.SubprocessCoder{Binary: bin}
					fixed, err := coder.Run(context.Background(), got.Summary, dir)
					if err != nil || fixed.Summary != "fixed" {
						t.Fatalf("headless fix: %+v, %v", fixed, err)
					}
				})
			} else if got != nil || err == nil {
				t.Fatalf("unexpected result %+v, %v", got, err)
			}
			if _, ok := runner.AsQuotaError(err); ok != (mode == "quota") {
				t.Fatalf("quota classification: %v", err)
			}
			if mode == "exit" {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 3 {
					t.Fatalf("shutdown: %v", err)
				}
			}
			if mode == "denied" && !errors.Is(err, errDenied) {
				t.Fatalf("denial: %v", err)
			}
			if mode != "cleanup" {
				if _, err := os.Stat(attemptDir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("attempt cleanup: %v", err)
				}
			}
		})
	}
}
