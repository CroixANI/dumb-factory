package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"dumb-factory/internal/dashboard"
	"dumb-factory/internal/store"
)

type progressResult struct {
	turn int
	err  error
}

func progressPublisher(write func(*store.Snapshot) error, done chan<- progressResult, stop <-chan struct{}) func(*store.Snapshot) {
	return func(s *store.Snapshot) {
		err := write(s)
		if err == nil && s.Health.StorageErrors != 0 {
			err = fmt.Errorf("telemetry storage errors: %d (%s)", s.Health.StorageErrors, s.Health.LastError)
		}
		if err == nil && len(s.Active) == 0 {
			return
		}
		result := progressResult{err: err}
		if len(s.Active) > 0 {
			result.turn = s.Active[0].CurrentTurn
		}
		select {
		case done <- result:
		case <-stop:
		}
	}
}

func TestProgressPublisherLateCallback(t *testing.T) {
	started, resume, stop := make(chan struct{}), make(chan struct{}), make(chan struct{})
	write := func(*store.Snapshot) error {
		close(started)
		<-resume
		return nil
	}
	publish := progressPublisher(write, make(chan progressResult), stop)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		publish(&store.Snapshot{Active: []store.RunSummary{{CurrentTurn: 1}}})
	}()
	<-started
	close(stop)
	close(resume)
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("late callback blocked without a receiver")
	}
}

func TestProgressPublisherStorageError(t *testing.T) {
	done := make(chan progressResult, 1)
	publish := progressPublisher(func(*store.Snapshot) error { return nil }, done, nil)
	publish(&store.Snapshot{Health: store.TelemetryHealth{StorageErrors: 1}})
	select {
	case result := <-done:
		if result.err == nil {
			t.Fatal("accepted snapshot with storage failure")
		}
	default:
		t.Fatal("missing failure notification")
	}
}

func BenchmarkProgressDashboard(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			st, err := store.Open(b.TempDir(), "owner", "repo")
			if err != nil {
				b.Fatal(err)
			}
			page := dashboard.NewStatic(dashboard.Path(st.Dir()), dashboard.StaticOptions{Repository: "owner/repo", Slots: 1})
			runs := make([]store.RunSummary, n)
			for i := range runs {
				runs[i] = store.RunSummary{RunID: fmt.Sprint(i), Status: store.StatusSucceeded, UpdatedAt: time.Unix(int64(i), 0)}
			}
			done := make(chan progressResult)
			stop := make(chan struct{})
			w, err := store.NewWriter(st, store.Recovery{Runs: runs}, store.WriterOptions{
				OnSnapshot: progressPublisher(page.Write, done, stop),
			})
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				close(stop)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if err := w.Close(ctx); err != nil {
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
					if got.err != nil {
						b.Fatal(got.err)
					}
					if got.turn != want {
						b.Fatalf("got turn %d, want %d", got.turn, want)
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
