package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

const runtimePrompt = "Check this project & report the result."

// Copies of the test executable stand in for installed native programs on
// every OS. Check the literal query argument and the harness stdin contract.
func runPathFixture() int {
	switch strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") {
	case "gh":
		if slices.Equal(os.Args[1:], []string{"api", "repos/o/r/milestones?state=open&per_page=100&page=1"}) {
			fmt.Println(`[{"number":7,"title":"release/0.0.7"}]`)
			return 0
		}
	case "project-coder":
		prompt, err := io.ReadAll(os.Stdin)
		if err == nil && string(prompt) == runtimePrompt && slices.Contains(os.Args[1:], "--json-schema") {
			fmt.Println(`{"type":"result","structured_output":{"status":"success","prUrl":null,"summary":"project checked"}}`)
			return 0
		}
	}
	return 1
}

func TestRestrictedRuntimePath(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	for _, name := range []string{"gh", "project-coder"} {
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		if err := os.WriteFile(filepath.Join(bin, name), program, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("DF_RUNTIME_PATH_FIXTURE", "1")
	t.Setenv("PATH", bin)
	ctx := context.Background()
	ms, err := github.ListOpenReleaseMilestones(ctx, "o", "r")
	if err != nil || len(ms) != 1 || ms[0].Number != 7 {
		t.Fatalf("release milestones = %v, %v", ms, err)
	}
	coder := runner.SubprocessCoder{Provider: "claude", Binary: "project-coder"}
	result, err := coder.Run(ctx, runtimePrompt, t.TempDir())
	if err != nil || result.Status != "success" || result.Summary != "project checked" {
		t.Fatalf("coder result = %v, %v", result, err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := github.ListOpenReleaseMilestones(ctx, "o", "r"); err == nil {
		t.Fatal("release discovery succeeded without gh")
	}
	if _, err := coder.Run(ctx, runtimePrompt, t.TempDir()); err == nil {
		t.Fatal("coder succeeded without the configured executable")
	}
}
