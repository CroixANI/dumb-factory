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

const (
	harnessOutputLimit     = 16 << 20
	harnessDiagnosticLimit = 64 << 10
)

const (
	transcriptStdout = "STDOUT"
	transcriptStderr = "STDERR"
)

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

func reserveTranscript(logDir, label string, startedAt time.Time) (*transcript, error) {
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return nil, fmt.Errorf("create log dir: %w", err)
	}
	pattern := fmt.Sprintf("%s-*-%s.log", startedAt.Format("20060102-150405"), sanitizeLabel(label))
	f, err := os.CreateTemp(logDir, pattern)
	if err != nil {
		return nil, fmt.Errorf("reserve transcript: %w", err)
	}
	return &transcript{path: f.Name(), w: f, closer: f, atLineStart: true}, nil
}

func (t *transcript) Path() string {
	if t == nil {
		return ""
	}
	return t.path
}

func (t *transcript) Err() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.err
}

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

func (t *transcript) writeString(s string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.writeLocked([]byte(s))
}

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

func (t *transcript) writeHeader(startedAt time.Time, binary, workDir string, args []string) {
	var sb strings.Builder
	fmt.Fprintf(&sb, "timestamp: %s\n", startedAt.Format(time.RFC3339))
	fmt.Fprintf(&sb, "binary:    %s\n", binary)
	fmt.Fprintf(&sb, "work_dir:  %s\n", workDir)
	fmt.Fprintf(&sb, "args:      %s\n", strings.Join(args, " "))
	t.writeString(sb.String())
}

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

type streamSink struct {
	section    string
	tr         *transcript
	terminal   io.Writer
	capture    io.Writer
	incomplete atomic.Bool
}

func (s *streamSink) Write(p []byte) (int, error) {
	s.tr.writeSection(s.section, p)
	if s.terminal != nil {
		_, _ = s.terminal.Write(p)
	}
	_, _ = s.capture.Write(p)
	return len(p), nil
}

type sinkWriter struct{ s *streamSink }

func (w sinkWriter) Write(p []byte) (int, error) { return w.s.Write(p) }

func (s *streamSink) ReadFrom(r io.Reader) (int64, error) {
	n, err := io.Copy(sinkWriter{s}, r)
	if err != nil {
		s.incomplete.Store(true)
	}
	return n, nil
}

type cappedBuffer struct {
	buf       []byte
	limit     int
	truncated bool
}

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

func (b *cappedBuffer) Bytes() []byte { return b.buf }

type tailBuffer struct {
	buf   []byte
	limit int
}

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
	if len(b.buf) > 2*b.limit {
		b.buf = append(b.buf[:0], b.buf[len(b.buf)-b.limit:]...)
	}
	return n, nil
}

func (b *tailBuffer) Bytes() []byte {
	if len(b.buf) > b.limit {
		return b.buf[len(b.buf)-b.limit:]
	}
	return b.buf
}

var errOutputTooLarge = errors.New("harness output exceeds size limit")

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

func warnTranscript(logger *slog.Logger, role, path string, err error) {
	logger.Warn("failed to save "+role+" run log; output was still drained",
		"log_file", path, "err", err)
}
