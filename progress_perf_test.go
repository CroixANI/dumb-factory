package main

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"dumb-factory/internal/dashboard"
	"dumb-factory/internal/store"
)

func BenchmarkProgressDashboard(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			st, err := store.Open(b.TempDir(), "owner", "repo")
			if err != nil {
				b.Fatal(err)
			}
			feed := newDashboardFeed(slog.Default(), dashboard.Path(st.Dir()), "owner/repo", 1)
			runs := make([]store.RunSummary, n)
			for i := range runs {
				runs[i] = store.RunSummary{RunID: fmt.Sprint(i), Status: store.StatusSucceeded, UpdatedAt: time.Unix(int64(i), 0)}
			}
			// Leave room for the final snapshot during Close.
			done := make(chan int, 1)
			w, err := store.NewWriter(st, store.Recovery{Runs: runs}, store.WriterOptions{OnSnapshot: func(s *store.Snapshot) {
				feed.publish(s)
				if len(s.Active) > 0 {
					done <- s.Active[0].CurrentTurn
				}
			}})
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				if err := w.Close(context.Background()); err != nil {
					b.Error(err)
				}
			})
			r, err := w.Begin(store.RunSummary{Slot: 1})
			if err != nil {
				b.Fatal(err)
			}
			waitForTurn := func(want int) {
				timer := time.NewTimer(10 * time.Second)
				defer timer.Stop()
				select {
				case got := <-done:
					if got != want {
						b.Fatalf("got turn %d, want %d", got, want)
					}
				case <-timer.C:
					b.Fatalf("timeout waiting for turn %d", want)
				}
			}
			waitForTurn(0)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 1; i <= b.N; i++ {
				w.Progress(r.RunID, "editing", i)
				waitForTurn(i)
			}
		})
	}
}
