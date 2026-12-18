package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLargeAgyReview(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX shell")
	}
	dir := t.TempDir()
	script := writeFakeBinary(t, dir, "agy", `#!/bin/sh
set -eu
printf '%s\n' "$@" > args
cat > input
echo '{"event":"init"}'
echo '{"event":"message","verdict":"request_changes"}'
echo '{"event":"result","result":{"status":"SUCCESS","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}}'
`)
	prompt := "marker-secret\n" + strings.Repeat("diff + строка\n", 12000) + "end-marker"
	r := SubprocessReviewer{Provider: "antigravity", Binary: script, Model: "model", Effort: "high", LogDir: dir, SuppressStderr: true}
	res, err := r.Review(context.Background(), prompt, dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != VerdictApprove {
		t.Fatalf("verdict %q", res.Verdict)
	}
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	args := read(filepath.Join(dir, "args"))
	for _, want := range []string{"--output-format\nstream-json\n", "--input-format\nstream-json\n", "-p=\n", "--sandbox\n", "--mode\nplan\n", "--json-schema\n" + reviewJSONSchema + "\n", "--model\nmodel\n", "--effort\nhigh\n"} {
		if !strings.Contains(args, want) {
			t.Errorf("missing argument %q", want)
		}
	}
	if strings.Contains(args, "marker-secret") || strings.Contains(read(res.LogFile), "marker-secret") {
		t.Fatal("prompt in arguments or log")
	}
	input := read(filepath.Join(dir, "input"))
	var turn struct {
		Event   string
		Message struct{ Content string }
	}
	if strings.Count(input, "\n") != 1 || json.Unmarshal([]byte(input), &turn) != nil || turn.Event != "user" || turn.Message.Content != prompt {
		t.Fatal("expected one complete user message")
	}
}

func TestAgyStreamRequiresTerminalSuccess(t *testing.T) {
	const good = `{"event":"result","result":{"status":"SUCCESS","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}}`
	for name, raw := range map[string]string{
		"empty":           "",
		"missing result":  `{"event":"message","verdict":"approve"}`,
		"truncated":       good[:len(good)-1],
		"duplicate":       good + "\n" + good,
		"trailing":        good + "\n" + `{"event":"message"}`,
		"error":           `{"event":"error"}` + "\n" + good,
		"failed":          strings.Replace(good, "SUCCESS", "ERROR", 1),
		"denied":          strings.Replace(good, `"status":`, `"denied_actions":[{}],"status":`, 1),
		"invalid verdict": strings.Replace(good, "approve", "unknown", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseStream(&agyDecoder{}, raw, ParseReviewOutput); err == nil {
				t.Fatal("accepted invalid stream")
			}
		})
	}
}
