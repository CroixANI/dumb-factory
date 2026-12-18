package delivery

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Split(strings.TrimSpace(b.buf.String()), "\n")
}

// logText returns the captured log output.
func logText(b *syncBuffer) string { return strings.Join(b.lines(), "\n") }

// logCallback runs a test hook on the goroutine emitting the log record.
type logCallback struct {
	slog.Handler
	onLog func(slog.Record)
}

func (h logCallback) Handle(ctx context.Context, record slog.Record) error {
	h.onLog(record)
	return h.Handler.Handle(ctx, record)
}

func (h logCallback) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

// errMilestoneIneligible stands in for the Milestone policy error that the
// release code returns from an archive resume check.
var errMilestoneIneligible = errors.New("milestone no longer eligible for closure")

func testArchivePR(prURL string, milestone int) github.ArchivePR {
	if prURL == "" {
		return github.ArchivePR{}
	}
	_, number, err := runner.ParsePRURL(prURL)
	if err != nil {
		panic(err)
	}
	return github.ArchivePR{
		URL: prURL, Number: number, Branch: github.ArchiveBranchName(milestone),
		HeadSHA: publishedSHA(0), MilestoneNumber: milestone,
	}
}

func completeMilestone() github.MilestoneInfo {
	return github.MilestoneInfo{
		Number:       2,
		Title:        "release/0.0.3",
		Description:  "See openspec/changes/lifecycle-auto/",
		State:        "open",
		OpenIssues:   0,
		ClosedIssues: 4,
	}
}
