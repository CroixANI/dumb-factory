package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func skipWithoutShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires POSIX /bin/sh")
	}
}

const coderSuccessJSON = `{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"success","prUrl":null,"branch":"feat/x","summary":"done"}}`

func TestReserveTranscriptSameLabelAndSecond(t *testing.T) {
	logDir := filepath.Join(t.TempDir(), "logs")
	startedAt := time.Date(2026, 12, 18, 2, 7, 2, 0, time.UTC)

	// Two repositories working on the same issue round share a log dir.
	a, err := reserveTranscript(logDir, "review-issue-5-round-1", startedAt)
	if err != nil {
		t.Fatalf("reserve a: %v", err)
	}
	b, err := reserveTranscript(logDir, "review-issue-5-round-1", startedAt)
	if err != nil {
		t.Fatalf("reserve b: %v", err)
	}
	if a.Path() == b.Path() {
		t.Fatalf("transcripts share a path: %s", a.Path())
	}
	for _, tr := range []*transcript{a, b} {
		base := filepath.Base(tr.Path())
		if !strings.HasPrefix(base, "20261218-020702-") || !strings.HasSuffix(base, "-review-issue-5-round-1.log") {
			t.Errorf("unexpected transcript name %q", base)
		}
	}

	a.writeSection(transcriptStdout, []byte("repo-a output\n"))
	b.writeSection(transcriptStdout, []byte("repo-b output\n"))
	if err := a.finish(time.Second, nil, nil, nil); err != nil {
		t.Fatalf("finish a: %v", err)
	}
	if err := b.finish(time.Second, nil, nil, nil); err != nil {
		t.Fatalf("finish b: %v", err)
	}
	gotA, _ := os.ReadFile(a.Path())
	gotB, _ := os.ReadFile(b.Path())
	if !strings.Contains(string(gotA), "repo-a output") || strings.Contains(string(gotA), "repo-b") {
		t.Errorf("transcript a corrupted:\n%s", gotA)
	}
	if !strings.Contains(string(gotB), "repo-b output") || strings.Contains(string(gotB), "repo-a") {
		t.Errorf("transcript b corrupted:\n%s", gotB)
	}

	if runtime.GOOS != "windows" {
		st, err := os.Stat(a.Path())
		if err != nil {
			t.Fatal(err)
		}
		if perm := st.Mode().Perm(); perm != 0o600 {
			t.Errorf("transcript mode = %o, want 600", perm)
		}
		dst, err := os.Stat(logDir)
		if err != nil {
			t.Fatal(err)
		}
		if perm := dst.Mode().Perm(); perm != 0o700 {
			t.Errorf("log dir mode = %o, want 700", perm)
		}
	}
}

func TestConcurrentCodersSameLabelKeepSeparateTranscripts(t *testing.T) {
	skipWithoutShell(t)
	logDir := filepath.Join(t.TempDir(), "logs")

	const n = 4
	var wg sync.WaitGroup
	results := make([]*CoderResult, n)
	errs := make([]error, n)
	// Finish writing all executables before any fork can inherit an open
	// writer for another coder's script and cause ETXTBSY on Linux.
	scripts := make([]string, n)
	for i := range scripts {
		scripts[i] = writeFakeBinary(t, t.TempDir(), "fake-claude.sh", fmt.Sprintf(`#!/bin/sh
cat >/dev/null
echo "marker-repo-%d" >&2
echo '%s'
`, i, coderSuccessJSON))
	}
	for i, script := range scripts {
		repo := filepath.Dir(script)
		c := &SubprocessCoder{Binary: script, LogDir: logDir, RunLabel: "issue-5", SuppressStderr: true}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = c.Run(context.Background(), "prompt", repo)
		}(i)
	}
	wg.Wait()

	// Skip only when Linux could not execute a fixture. A different
	// failure in a sibling must still fail the test.
	busy := false
	for i, err := range errs {
		if runtime.GOOS == "linux" && IsNotStarted(err) && errors.Is(err, syscall.ETXTBSY) {
			busy = true
		} else if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}
	if busy {
		t.Skip("Linux could not start a busy test executable (ETXTBSY)")
	}

	seen := map[string]bool{}
	for i := 0; i < n; i++ {
		path := results[i].LogFile
		if seen[path] {
			t.Fatalf("duplicate transcript path %s", path)
		}
		seen[path] = true
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for j := 0; j < n; j++ {
			has := strings.Contains(string(data), fmt.Sprintf("marker-repo-%d", j))
			if has != (i == j) {
				t.Errorf("transcript %d contains marker %d = %v:\n%s", i, j, has, data)
			}
		}
	}
	entries, err := os.ReadDir(logDir)
	if err != nil || len(entries) != n {
		t.Fatalf("expected %d transcripts, got %d (err=%v)", n, len(entries), err)
	}
}

func TestRunHarnessLargeOutputStaysBounded(t *testing.T) {
	skipWithoutShell(t)
	limits := harnessLimits{output: 4096, diagnostic: 512, line: harnessLineLimit}
	execution := harnessExecution{limits: limits}
	dir := t.TempDir()
	logDir := filepath.Join(dir, "logs")

	t.Run("large stderr with valid stdout", func(t *testing.T) {
		// ~200 KiB of stderr followed by a small valid payload.
		script := writeFakeBinary(t, dir, "noisy-stderr.sh", `#!/bin/sh
cat >/dev/null
i=0
while [ $i -lt 2000 ]; do
  echo "stderr line $i padded with text to make the stream large enough........" >&2
  i=$((i+1))
done
echo "final stderr marker" >&2
echo '`+coderSuccessJSON+`'
`)
		c := &SubprocessCoder{Binary: script, LogDir: logDir, RunLabel: "big-stderr", SuppressStderr: true, execution: execution}
		res, err := c.Run(context.Background(), "p", dir)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		data, err := os.ReadFile(res.LogFile)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "stderr line 0 ") || !strings.Contains(string(data), "stderr line 1999 ") ||
			!strings.Contains(string(data), "final stderr marker") {
			t.Errorf("transcript lost raw stderr (size %d)", len(data))
		}
	})

	t.Run("stderr tail and stdout prefix are capped", func(t *testing.T) {
		script := writeFakeBinary(t, dir, "noisy-both.sh", `#!/bin/sh
cat >/dev/null
i=0
while [ $i -lt 2000 ]; do
  echo "stdout record $i ........................................................"
  echo "stderr record $i" >&2
  i=$((i+1))
done
echo "last stderr" >&2
`)
		inv := &harnessInvocation{provider: ProviderClaude, binary: script}
		run := runHarness(context.Background(), inv, "p", dir, harnessOptions{role: "coder", label: "big-both", logDir: logDir, suppressStderr: true, execution: execution})
		_, parseErr := parseHarnessOutput(run, ParseCoderOutput)
		path := run.finish(parseErr)

		if len(run.stdout) != limits.output {
			t.Errorf("stdout capture = %d bytes, want %d", len(run.stdout), limits.output)
		}
		if len(run.stderr) != limits.diagnostic {
			t.Errorf("stderr capture = %d bytes, want %d", len(run.stderr), limits.diagnostic)
		}
		if !bytes.HasSuffix(run.stderr, []byte("last stderr\n")) {
			t.Errorf("stderr tail lost the latest diagnostics: %q", run.stderr)
		}
		if !errors.Is(parseErr, errOutputTooLarge) || !strings.Contains(parseErr.Error(), fmt.Sprintf("larger than %d bytes", limits.output)) {
			t.Errorf("oversized stdout must fail closed, got %v", parseErr)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "stdout record 1999 ") || !strings.Contains(string(data), "stderr record 1999") {
			t.Errorf("transcript missing raw output (size %d)", len(data))
		}
		if !strings.Contains(string(data), "parse_err:") {
			t.Errorf("transcript missing parse error footer")
		}
	})

	t.Run("oversized codex output file", func(t *testing.T) {
		outPath := filepath.Join(dir, "codex-out.json")
		script := writeFakeBinary(t, dir, "big-out.sh", `#!/bin/sh
cat >/dev/null
head -c 10000 /dev/zero | tr '\0' 'x' > "$1"
`)
		inv := &harnessInvocation{provider: ProviderCodex, binary: script, args: []string{outPath}, outPath: outPath}
		run := runHarness(context.Background(), inv, "p", dir, harnessOptions{role: "reviewer", suppressStderr: true, execution: execution})
		_, parseErr := parseHarnessOutput(run, ParseReviewOutput)
		run.finish(parseErr)
		if !errors.Is(parseErr, errOutputTooLarge) {
			t.Fatalf("oversized output file must fail closed, got %v", parseErr)
		}
		if len(run.outputFile) > limits.output {
			t.Errorf("output file capture %d exceeds limit", len(run.outputFile))
		}
	})
}

// partialWriter accepts the first limit bytes and then fails, reporting a
// partial write for the call that crosses the limit.
type partialWriter struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	limit  int
	calls  int
	closed bool
}

func (w *partialWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	room := w.limit - w.buf.Len()
	if room >= len(p) {
		return w.buf.Write(p)
	}
	if room > 0 {
		w.buf.Write(p[:room])
	} else {
		room = 0
	}
	return room, errors.New("disk full")
}

func (w *partialWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	return nil
}

func TestRunHarnessKeepsDrainingAfterTranscriptFailure(t *testing.T) {
	skipWithoutShell(t)
	dir := t.TempDir()
	// Enough output to fill OS pipe buffers many times over: a sink that
	// stopped draining would deadlock the child.
	script := writeFakeBinary(t, dir, "chatty.sh", `#!/bin/sh
cat >/dev/null
i=0
while [ $i -lt 5000 ]; do
  echo "progress $i ................................................................" >&2
  i=$((i+1))
done
echo '`+coderSuccessJSON+`'
`)
	w := &partialWriter{limit: 1000}
	tr := &transcript{path: filepath.Join(dir, "fake.log"), w: w, closer: w, atLineStart: true}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	inv := &harnessInvocation{provider: ProviderClaude, binary: script}
	run := runHarnessWith(ctx, inv, "p", dir, harnessOptions{role: "coder", suppressStderr: true, logger: logger}, tr)
	res, parseErr := parseHarnessOutput(run, ParseCoderOutput)
	path := run.finish(parseErr)

	if run.runErr != nil {
		t.Fatalf("child should exit normally after draining, got %v", run.runErr)
	}
	if parseErr != nil || res.Summary != "done" {
		t.Fatalf("structured parsing must survive sink failure: res=%+v err=%v", res, parseErr)
	}
	if path != tr.path {
		t.Errorf("partial transcript path = %q, want %q", path, tr.path)
	}
	if w.buf.Len() != 1000 {
		t.Errorf("sink received %d bytes, want exactly the 1000 accepted", w.buf.Len())
	}
	callsAfterFailure := w.calls
	tr.writeString("more")
	if w.calls != callsAfterFailure {
		t.Errorf("transcript kept writing after failure")
	}
	if !w.closed {
		t.Error("transcript sink not closed")
	}
	if err := tr.Err(); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("Err() = %v, want disk full", err)
	}
	if !strings.Contains(logs.String(), "failed to save coder run log") {
		t.Errorf("missing storage warning in logs: %s", logs.String())
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) / 2, nil }

func TestTranscriptShortWriteIsFailure(t *testing.T) {
	tr := &transcript{w: shortWriter{}, atLineStart: true}
	tr.writeSection(transcriptStdout, []byte("hello\n"))
	if err := tr.Err(); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("Err() = %v, want io.ErrShortWrite", err)
	}
	if err := tr.finish(0, nil, nil, nil); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("finish() = %v, want io.ErrShortWrite", err)
	}
	// finish is idempotent.
	if err := tr.finish(0, nil, nil, nil); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("second finish() = %v", err)
	}
}

type failingWriter struct{ calls int }

func (f *failingWriter) Write([]byte) (int, error) {
	f.calls++
	return 0, errors.New("terminal closed")
}

func TestStreamSinkIgnoresTerminalFailures(t *testing.T) {
	term := &failingWriter{}
	capture := &cappedBuffer{limit: 100}
	s := &streamSink{section: transcriptStderr, terminal: term, capture: capture}
	for i := 0; i < 3; i++ {
		if n, err := s.Write([]byte("abc")); n != 3 || err != nil {
			t.Fatalf("Write = (%d, %v), want (3, nil)", n, err)
		}
	}
	if term.calls != 3 || string(capture.Bytes()) != "abcabcabc" {
		t.Errorf("terminal calls=%d capture=%q", term.calls, capture.Bytes())
	}
}

func TestTranscriptSectionMarkers(t *testing.T) {
	var buf bytes.Buffer
	tr := &transcript{w: &buf, atLineStart: true}
	tr.writeSection(transcriptStdout, []byte("partial"))
	tr.writeSection(transcriptStderr, []byte("err line\n"))
	tr.writeSection(transcriptStderr, []byte("err line 2\n"))
	tr.writeSection(transcriptStdout, []byte(" rest\n"))
	want := "--- STDOUT ---\npartial\n--- STDERR ---\nerr line\nerr line 2\n--- STDOUT ---\n rest\n"
	if buf.String() != want {
		t.Errorf("transcript =\n%q\nwant\n%q", buf.String(), want)
	}
}

func TestRunHarnessCancellationReleasesResources(t *testing.T) {
	skipWithoutShell(t)
	dir := t.TempDir()
	logDir := filepath.Join(dir, "logs")
	started := filepath.Join(dir, "started")
	script := writeFakeBinary(t, dir, "slow.sh", `#!/bin/sh
cat >/dev/null
echo "before cancel"
echo "stderr before cancel" >&2
touch "`+started+`"
exec sleep 60
`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(started); err == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()

	begin := time.Now()
	inv := &harnessInvocation{provider: ProviderClaude, binary: script}
	run := runHarness(ctx, inv, "p", dir, harnessOptions{role: "coder", label: "cancel", logDir: logDir, suppressStderr: true})
	_, parseErr := parseHarnessOutput(run, ParseCoderOutput)
	path := run.finish(parseErr)

	if elapsed := time.Since(begin); elapsed > 30*time.Second {
		t.Fatalf("cancellation took %s", elapsed)
	}
	if !errors.Is(run.runErr, context.Canceled) {
		t.Fatalf("run error = %v, want context.Canceled", run.runErr)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"args:", "before cancel", "stderr before cancel", "run_err:"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("transcript missing %q:\n%s", want, data)
		}
	}
	// The transcript is closed: the directory can be removed cleanly.
	if err := os.RemoveAll(logDir); err != nil {
		t.Errorf("cleanup log dir: %v", err)
	}
}

func TestSubprocessCoderLogDirFailureIsNonFatal(t *testing.T) {
	skipWithoutShell(t)
	dir := t.TempDir()
	blocked := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := writeFakeBinary(t, dir, "fake.sh", `#!/bin/sh
cat >/dev/null
echo '`+coderSuccessJSON+`'
`)
	var logs bytes.Buffer
	c := &SubprocessCoder{Binary: script, LogDir: filepath.Join(blocked, "logs"), SuppressStderr: true,
		Logger: slog.New(slog.NewTextHandler(&logs, nil))}
	res, err := c.Run(context.Background(), "p", dir)
	if err != nil {
		t.Fatalf("Run must succeed without a transcript: %v", err)
	}
	if res.LogFile != "" {
		t.Errorf("LogFile = %q, want empty", res.LogFile)
	}
	if !strings.Contains(logs.String(), "failed to save coder run log") {
		t.Errorf("missing warning: %s", logs.String())
	}
}

func TestCappedBuffer(t *testing.T) {
	b := &cappedBuffer{limit: 5}
	for _, s := range []string{"ab", "cd", "efg", "h"} {
		if n, err := b.Write([]byte(s)); n != len(s) || err != nil {
			t.Fatalf("Write(%q) = (%d, %v)", s, n, err)
		}
	}
	if string(b.Bytes()) != "abcde" || !b.truncated {
		t.Errorf("got %q truncated=%v", b.Bytes(), b.truncated)
	}
	exact := &cappedBuffer{limit: 3}
	_, _ = exact.Write([]byte("abc"))
	if exact.truncated {
		t.Error("exact fit must not be truncated")
	}
}

func TestTailBuffer(t *testing.T) {
	b := &tailBuffer{limit: 4}
	for i := 0; i < 100; i++ {
		_, _ = b.Write([]byte{byte('a' + i%26)})
		if cap(b.buf) > 64 {
			t.Fatalf("tail buffer grew to %d", cap(b.buf))
		}
	}
	if got := string(b.Bytes()); got != "stuv" {
		t.Errorf("tail = %q, want stuv", got)
	}
	_, _ = b.Write([]byte("0123456789"))
	if got := string(b.Bytes()); got != "6789" {
		t.Errorf("tail = %q, want 6789", got)
	}
	none := &tailBuffer{}
	if n, _ := none.Write([]byte("x")); n != 1 || len(none.Bytes()) != 0 {
		t.Error("zero-limit tail must discard")
	}
}
