package runner

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Memory bounds for one harness invocation. Raw output of any size is
// streamed to the transcript on disk; only these prefixes and tails are kept
// in memory. They are variables so tests can lower them.
var (
	// harnessOutputLimit caps the stdout (or codex output file) bytes kept
	// for structured parsing. Larger payloads fail validation.
	harnessOutputLimit = 16 << 20
	// harnessDiagnosticLimit caps the stderr tail kept for diagnostics.
	harnessDiagnosticLimit = 64 << 10
)

// Transcript section markers.
const (
	transcriptStdout = "STDOUT"
	transcriptStderr = "STDERR"
)

// transcript is a private, exclusively reserved run log that receives harness
// stdout and stderr as they arrive. Writes never fail from the caller's point
// of view: after the first storage error the transcript stops writing, records
// the error and keeps accepting (discarding) data so output pipes are always
// drained. It is safe for concurrent use by the stdout and stderr copiers.
type transcript struct {
	mu          sync.Mutex
	path        string
	w           io.Writer
	closer      io.Closer
	err         error
	section     string
	atLineStart bool
	closed      bool
}

// reserveTranscript creates logDir (0700) and exclusively creates a new 0600
// transcript named "<timestamp>-<random>-<label>.log". The random component
// guarantees that invocations sharing a log directory, label and start second
// (for example two repositories working on the same issue number) never open
// the same file.
func reserveTranscript(logDir, label string, startedAt time.Time) (*transcript, error) {
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return nil, fmt.Errorf("create log dir: %w", err)
	}
	pattern := fmt.Sprintf("%s-*-%s.log", startedAt.Format("20060102-150405"), sanitizeLabel(label))
	// os.CreateTemp opens with O_CREATE|O_EXCL and mode 0600.
	f, err := os.CreateTemp(logDir, pattern)
	if err != nil {
		return nil, fmt.Errorf("reserve transcript: %w", err)
	}
	return &transcript{path: f.Name(), w: f, closer: f, atLineStart: true}, nil
}

// Path returns the transcript file path.
func (t *transcript) Path() string {
	if t == nil {
		return ""
	}
	return t.path
}

// Err returns the first storage error, if any.
func (t *transcript) Err() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.err
}

// writeLocked writes p to the sink unless a previous write failed. A short
// write without an error is treated as a failure too.
func (t *transcript) writeLocked(p []byte) {
	if t.err != nil || t.closed || len(p) == 0 {
		return
	}
	n, err := t.w.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	if err != nil {
		t.err = fmt.Errorf("write transcript: %w", err)
		return
	}
	t.atLineStart = p[len(p)-1] == '\n'
}

// writeString appends free-form transcript text (headers and footers).
func (t *transcript) writeString(s string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.writeLocked([]byte(s))
}

// writeSection appends raw output from the named stream, inserting a section
// marker whenever the active stream changes.
func (t *transcript) writeSection(section string, p []byte) {
	if t == nil || len(p) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.section != section {
		prefix := "\n"
		if t.atLineStart {
			prefix = ""
		}
		t.writeLocked([]byte(prefix + "--- " + section + " ---\n"))
		t.section = section
	}
	t.writeLocked(p)
}

// writeHeader records invocation metadata. Prompts are never included: they
// are passed via stdin or cmd.Args only, never via inv.args.
func (t *transcript) writeHeader(startedAt time.Time, binary, workDir string, args []string) {
	var sb strings.Builder
	fmt.Fprintf(&sb, "timestamp: %s\n", startedAt.Format(time.RFC3339))
	fmt.Fprintf(&sb, "binary:    %s\n", binary)
	fmt.Fprintf(&sb, "work_dir:  %s\n", workDir)
	fmt.Fprintf(&sb, "args:      %s\n", strings.Join(args, " "))
	t.writeString(sb.String())
}

// finish appends the codex output file (when present) and the outcome
// footer, then closes the file. It returns the first storage error, if any.
func (t *transcript) finish(elapsed time.Duration, outputFile []byte, runErr, parseErr error) error {
	if t == nil {
		return nil
	}
	var sb strings.Builder
	if len(outputFile) > 0 {
		sb.WriteString("\n--- OUTPUT FILE ---\n")
		sb.Write(outputFile)
	}
	sb.WriteString("\n--- RESULT ---\n")
	fmt.Fprintf(&sb, "duration:  %s\n", elapsed.Round(time.Millisecond))
	if runErr != nil {
		fmt.Fprintf(&sb, "run_err:   %v\n", runErr)
	}
	if parseErr != nil {
		fmt.Fprintf(&sb, "parse_err: %v\n", parseErr)
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return t.err
	}
	t.writeLocked([]byte(sb.String()))
	t.closed = true
	if t.closer != nil {
		if err := t.closer.Close(); err != nil && t.err == nil {
			t.err = fmt.Errorf("close transcript: %w", err)
		}
	}
	return t.err
}

// streamSink receives one output channel of a harness subprocess. It tees the
// data to the transcript, an optional live terminal and a bounded in-memory
// capture. It always reports full success so that exec keeps draining the
// pipe after any sink failure.
type streamSink struct {
	section  string
	tr       *transcript
	terminal io.Writer
	capture  io.Writer
	// incomplete is set when the pipe feeding the sink failed before EOF: exec
	// closed it after WaitDelay because a process still held its write end.
	incomplete atomic.Bool
}

// Write implements io.Writer.
func (s *streamSink) Write(p []byte) (int, error) {
	s.tr.writeSection(s.section, p)
	if s.terminal != nil {
		_, _ = s.terminal.Write(p) // terminal failures must not stop draining
	}
	_, _ = s.capture.Write(p)
	return len(p), nil
}

// sinkWriter hides ReadFrom so that io.Copy in ReadFrom does not recurse.
type sinkWriter struct{ s *streamSink }

func (w sinkWriter) Write(p []byte) (int, error) { return w.s.Write(p) }

// ReadFrom drains r like exec's own copy and, unlike it, notices a read that
// failed before EOF. exec reports a forced pipe close as ErrWaitDelay only when
// the command otherwise succeeded: a non-zero exit hides it, although a child
// may still hold the pipe and write in the working directory. The error is
// swallowed as before; only incomplete records it.
func (s *streamSink) ReadFrom(r io.Reader) (int64, error) {
	n, err := io.Copy(sinkWriter{s}, r)
	if err != nil {
		s.incomplete.Store(true)
	}
	return n, nil
}

// cappedBuffer keeps the first limit bytes written to it and records whether
// anything was dropped. Writes always succeed.
type cappedBuffer struct {
	buf       []byte
	limit     int
	truncated bool
}

// Write implements io.Writer.
func (b *cappedBuffer) Write(p []byte) (int, error) {
	room := b.limit - len(b.buf)
	switch {
	case room >= len(p):
		b.buf = append(b.buf, p...)
	case room > 0:
		b.buf = append(b.buf, p[:room]...)
		b.truncated = true
	case len(p) > 0:
		b.truncated = true
	}
	return len(p), nil
}

// Bytes returns the retained prefix.
func (b *cappedBuffer) Bytes() []byte { return b.buf }

// tailBuffer keeps the last limit bytes written to it. Writes always succeed.
type tailBuffer struct {
	buf   []byte
	limit int
}

// Write implements io.Writer.
func (b *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.limit <= 0 {
		return n, nil
	}
	if len(p) >= b.limit {
		b.buf = append(b.buf[:0], p[len(p)-b.limit:]...)
		return n, nil
	}
	b.buf = append(b.buf, p...)
	// Compact only after doubling to keep appends amortized O(1).
	if len(b.buf) > 2*b.limit {
		b.buf = append(b.buf[:0], b.buf[len(b.buf)-b.limit:]...)
	}
	return n, nil
}

// Bytes returns the retained tail.
func (b *tailBuffer) Bytes() []byte {
	if len(b.buf) > b.limit {
		return b.buf[len(b.buf)-b.limit:]
	}
	return b.buf
}

// errOutputTooLarge reports a final payload beyond harnessOutputLimit.
var errOutputTooLarge = errors.New("harness output exceeds size limit")

// readBoundedFile reads at most limit bytes of path, reporting
// errOutputTooLarge when the file is larger.
func readBoundedFile(path string, limit int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return data[:limit], fmt.Errorf("%w: output file is larger than %d bytes", errOutputTooLarge, limit)
	}
	return data, nil
}

// warnTranscript logs a transcript storage failure once per invocation.
func warnTranscript(logger *slog.Logger, role, path string, err error) {
	logger.Warn("failed to save "+role+" run log; output was still drained",
		"log_file", path, "err", err)
}
