package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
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

func TestAgyHeadlessArgvBoundary(t *testing.T) {
	limit := 120 << 10
	if runtime.GOOS == "windows" {
		limit = 12 << 10
	}
	for _, size := range []int{limit - 1, limit, limit + 1, 1 << 20} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			prompt := strings.Repeat("x", size)
			r := SubprocessReviewer{Provider: "agy"}
			inv, err := r.buildInvocation(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			input, err := prepareAgyInput(inv, prompt)
			if err != nil {
				t.Fatal(err)
			}
			cmd := harnessCommand(context.Background(), inv, input, ".")
			if size <= limit {
				if cmd.Stdin != nil || !hasFlag(cmd.Args, "-p="+prompt) || hasFlag(cmd.Args, "--input-format") {
					t.Fatal("expected entire prompt in argv")
				}
				return
			}
			if cmd.Stdin == nil || !hasFlag(cmd.Args, "-p=") || hasFlag(cmd.Args, "-p="+prompt) {
				t.Fatal("expected streamed input")
			}
			b, err := io.ReadAll(cmd.Stdin)
			var event struct {
				Event   string
				Message struct{ Content string }
			}
			if err != nil || json.Unmarshal(b, &event) != nil || event.Event != "user" || event.Message.Content != prompt {
				t.Fatal("incomplete user event")
			}
		})
	}
}

func TestAgyHeadlessFailureBaseline(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake CLI requires POSIX shell")
	}
	dir := t.TempDir()
	prompt := strings.Repeat("x", agyInlineLimit()+1)
	r := SubprocessReviewer{Provider: "agy", Binary: filepath.Join(dir, "absent"), LogDir: dir, SuppressStderr: true}
	_, err := r.Review(context.Background(), prompt, dir)
	var notStarted *NotStartedError
	if !errors.As(err, &notStarted) {
		t.Fatalf("expected spawn failure, got %v", err)
	}

	r.Binary = writeFakeBinary(t, dir, "stdin", "#!/bin/sh\ncat >/dev/null\n")
	readErr := errors.New("fixture stdin read failed")
	r.execution.command = func(ctx context.Context, inv *harnessInvocation, input, dir string) *exec.Cmd {
		cmd := harnessCommand(ctx, inv, input, dir)
		cmd.Stdin = iotest.ErrReader(readErr)
		return cmd
	}
	_, err = r.Review(context.Background(), prompt, dir)
	if !errors.Is(err, readErr) || errors.As(err, &notStarted) {
		t.Fatalf("expected stdin copy failure after spawn, got %v", err)
	}

	r.execution.command = nil
	for _, tc := range []struct {
		name, diagnostic string
		code             int
	}{
		{"cli", "unknown option --input-format", 2},
		{"context", "model context window exceeded", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r.Binary = writeFakeBinary(t, dir, tc.name, fmt.Sprintf("#!/bin/sh\ncat >/dev/null\necho '%s' >&2\nexit %d\n", tc.diagnostic, tc.code))
			r.RunLabel = tc.name
			_, err := r.Review(context.Background(), prompt, dir)
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != tc.code {
				t.Fatalf("expected CLI exit %d, got %v", tc.code, err)
			}
			logs, err := filepath.Glob(filepath.Join(dir, "*-"+tc.name+".log"))
			if err != nil || len(logs) != 1 {
				t.Fatalf("expected one transcript, got %v, %v", logs, err)
			}
			data, err := os.ReadFile(logs[0])
			if err != nil || !strings.Contains(string(data), tc.diagnostic) {
				t.Fatalf("missing private diagnostic %q: %v", tc.diagnostic, err)
			}
		})
	}
}
