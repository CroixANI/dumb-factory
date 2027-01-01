package toolversion

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/testcmd"
)

func TestMain(m *testing.M) {
	testcmd.Dispatch(runFixture)
	os.Exit(m.Run())
}

func runFixture(c testcmd.Command) int {
	switch c.Mode {
	case "version":
		if c.Arg(0) != versionFlag || len(c.Args) != 1 {
			return 2
		}
		fmt.Print(c.Data[0])
		return 0
	case "stall":
		time.Sleep(time.Minute)
		return 0
	}
	return 3
}

func TestReadRecordsFirstLineOfEachTool(t *testing.T) {
	bin := t.TempDir()
	git := testcmd.Install(t, filepath.Join(bin, "git"), "version", "git version 2.56.1\n")
	claude := testcmd.Install(t, filepath.Join(bin, "claude"), "version", "2.1.346 (Claude Code)\nextra detail\n")

	got := Read(context.Background(), 30*time.Second, []string{git, claude})

	want := []Version{{Name: git, Version: "git version 2.56.1"}, {Name: claude, Version: "2.1.346 (Claude Code)"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("versions = %#v, want %#v", got, want)
	}
}

func TestReadRecordsUnknownForFailedOrMissingTool(t *testing.T) {
	bin := t.TempDir()
	failing := testcmd.Install(t, filepath.Join(bin, "gh"), "fail")
	empty := testcmd.Install(t, filepath.Join(bin, "codex"), "version", "\n")
	missing := filepath.Join(bin, "agy-missing")

	got := Read(context.Background(), 30*time.Second, []string{failing, empty, missing})

	for i, v := range got {
		if v.Version != Unknown {
			t.Fatalf("versions[%d] = %#v, want unknown", i, v)
		}
	}
}

func TestReadStopsWaitingAtTimeout(t *testing.T) {
	bin := t.TempDir()
	stalled := testcmd.Install(t, filepath.Join(bin, "agy"), "stall")
	quick := testcmd.Install(t, filepath.Join(bin, "git"), "version", "git version 2.56.1\n")
	timeout := 3 * time.Second

	started := time.Now()
	got := Read(context.Background(), timeout, []string{stalled, quick})
	elapsed := time.Since(started)

	if elapsed > timeout+time.Second {
		t.Fatalf("Read took %s, want at most %s", elapsed, timeout)
	}
	if got[0].Version != Unknown {
		t.Fatalf("stalled tool version = %q, want unknown", got[0].Version)
	}
	if got[1].Version != "git version 2.56.1" {
		t.Fatalf("quick tool version = %q, want the answer", got[1].Version)
	}
}

func TestReadWithCanceledContextRecordsUnknown(t *testing.T) {
	bin := t.TempDir()
	git := testcmd.Install(t, filepath.Join(bin, "git"), "version", "git version 2.56.1\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	got := Read(ctx, time.Second, []string{git})

	if got[0].Version != Unknown {
		t.Fatalf("version = %q, want unknown", got[0].Version)
	}
}

func TestCleanBoundsTextAndRemovesControlCharacters(t *testing.T) {
	long := strings.Repeat("v", MaxLength+20)
	tests := map[string]struct {
		in   string
		want string
	}{
		"first line":         {in: "  codex-cli 0.177.3 \r\nsecond", want: "codex-cli 0.177.3"},
		"control characters": {in: "gh\x1b[1m version\x00 2\t.106", want: "gh[1m version 2.106"},
		"length bound":       {in: long, want: long[:MaxLength]},
		"blank":              {in: " \t\r\n", want: Unknown},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if got := Clean(tc.in); got != tc.want {
				t.Fatalf("Clean(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestToolsListsGitGhAndDistinctAgents(t *testing.T) {
	got := Tools("claude", " codex ", "claude", "", "gh")
	want := []string{"git", "gh", "claude", "codex"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Tools = %v, want %v", got, want)
	}
}
