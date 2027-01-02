package launch

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestFailureBeforeStart(t *testing.T) {
	cause := errors.New("skill missing")
	for _, tc := range []struct {
		name  string
		steps func(context.Context)
		want  error
	}{
		{"no report", func(context.Context) {}, nil},
		{"failed before start", func(ctx context.Context) { Failed(ctx, cause) }, cause},
		{"failed after start", func(ctx context.Context) { Started(ctx); Failed(ctx, cause) }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, attempt := Track(context.Background(), nil)
			tc.steps(ctx)
			if got := attempt.FailureBeforeStart(); !errors.Is(got, tc.want) {
				t.Fatalf("failure = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStartReachesEnclosingObserverOnly(t *testing.T) {
	starts := 0
	parent, outer := Track(context.Background(), func() { starts++ })
	first, _ := Track(parent, nil)
	second, sibling := Track(parent, nil)
	cause := errors.New("worktree")
	Failed(second, cause)
	Started(first)
	if starts != 1 || !errors.Is(sibling.FailureBeforeStart(), cause) || outer.FailureBeforeStart() != nil {
		t.Fatalf("starts = %d, sibling failure = %v, outer failure = %v", starts, sibling.FailureBeforeStart(), outer.FailureBeforeStart())
	}
}

func TestUntrackedContextIsIgnored(*testing.T) {
	Started(context.Background())
	Failed(context.Background(), errors.New("ignored"))
}

type fakeProcess struct {
	cmd    *exec.Cmd
	attach error
}

func (p fakeProcess) Command() *exec.Cmd { return p.cmd }

func (p fakeProcess) Start() error {
	if err := p.cmd.Start(); err != nil {
		return err
	}
	return errors.Join(p.attach, p.cmd.Wait())
}

func TestStartReportsEverySpawnedProcess(t *testing.T) {
	attach := errors.New("assign process to job object")
	missing := filepath.Join(t.TempDir(), "missing")
	for _, tc := range []struct {
		name    string
		process fakeProcess
		starts  int
		want    error
	}{
		{"started", fakeProcess{cmd: exec.Command(os.Args[0], "-test.run=^$")}, 1, nil},
		{"attachment failed", fakeProcess{cmd: exec.Command(os.Args[0], "-test.run=^$"), attach: attach}, 1, attach},
		{"not spawned", fakeProcess{cmd: exec.Command(missing)}, 0, fs.ErrNotExist},
	} {
		t.Run(tc.name, func(t *testing.T) {
			starts := 0
			ctx, attempt := Track(context.Background(), func() { starts++ })
			err := Start(ctx, tc.process)
			early := Failed(ctx, err)
			if starts != tc.starts || !errors.Is(err, tc.want) || early != (tc.starts == 0) || (attempt.FailureBeforeStart() == nil) != (tc.starts == 1) {
				t.Fatalf("starts = %d, err = %v, before start = %v", starts, err, early)
			}
		})
	}
}

func TestGuardsSurroundTheStart(t *testing.T) {
	refused := errors.New("refused")
	for _, refuse := range []bool{false, true} {
		var order []string
		starts := 0
		ctx, _ := Track(context.Background(), func() { starts++ })
		ctx = Guard(ctx, func(start func() error) error {
			order = append(order, "outer")
			if refuse {
				return refused
			}
			return start()
		})
		ctx = Guard(ctx, func(start func() error) error {
			order = append(order, "inner")
			return start()
		})
		process := fakeProcess{cmd: exec.Command(os.Args[0], "-test.run=^$")}
		err := Start(ctx, process)
		if refuse {
			if !errors.Is(err, refused) || starts != 0 || process.cmd.Process != nil || !slices.Equal(order, []string{"outer"}) {
				t.Errorf("refused start: err = %v, starts = %d, guards = %v", err, starts, order)
			}
			continue
		}
		if err != nil || starts != 1 || !slices.Equal(order, []string{"outer", "inner"}) {
			t.Errorf("admitted start: err = %v, starts = %d, guards = %v", err, starts, order)
		}
	}
}

func TestAdmitRunsTheStartInsideTheGuard(t *testing.T) {
	refused := errors.New("settings changed")
	starts := 0
	start := func() error { starts++; return nil }
	if err := Admit(context.Background(), start); err != nil || starts != 1 {
		t.Fatalf("unguarded start = %v, starts %d", err, starts)
	}
	open := Guard(context.Background(), func(start func() error) error { return start() })
	if err := Admit(open, start); err != nil || starts != 2 {
		t.Fatalf("admitted start = %v, starts %d", err, starts)
	}
	closed := Guard(context.Background(), func(func() error) error { return refused })
	if err := Admit(closed, start); !errors.Is(err, refused) || starts != 2 {
		t.Fatalf("refused start = %v, starts %d", err, starts)
	}
}

func TestCallIsReportedAtTheProviderBoundary(t *testing.T) {
	refused := errors.New("refused")
	prompt := func(ctx context.Context, _ Process) error { Called(ctx); return nil }
	missing := filepath.Join(t.TempDir(), "missing")
	for _, tc := range []struct {
		name    string
		start   func(context.Context, Process) error
		program string
		guard   error
		attach  error
		want    bool
	}{
		{"started program", Start, os.Args[0], nil, nil, true},
		{"refused program", Start, os.Args[0], refused, nil, false},
		{"missing program", Start, missing, nil, nil, false},
		{"program without its job", Start, os.Args[0], nil, refused, true},
		{"session without a prompt", StartSession, os.Args[0], nil, nil, false},
		{"session without its job", StartSession, os.Args[0], nil, refused, false},
		{"prompt", prompt, os.Args[0], nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, called := TrackCall(context.Background())
			ctx = Guard(ctx, func(start func() error) error {
				if tc.guard != nil {
					return tc.guard
				}
				return start()
			})
			err := tc.start(ctx, fakeProcess{cmd: exec.Command(tc.program, "-test.run=^$"), attach: tc.attach})
			if called.Load() != tc.want || (err == nil) != (tc.guard == nil && tc.attach == nil && tc.program != missing) {
				t.Fatalf("called = %t, err = %v", called.Load(), err)
			}
		})
	}
	Called(context.Background())
}

func TestSubmitOrdersTheCallBeforeLaterChanges(t *testing.T) {
	var mu sync.Mutex
	changed := make(chan struct{})
	written := false
	ctx, called := TrackCall(context.Background())
	ctx = Guard(ctx, func(start func() error) error {
		mu.Lock()
		defer mu.Unlock()
		go func() {
			defer close(changed)
			mu.Lock()
			defer mu.Unlock()
			if !written {
				t.Error("the change came between the decision and the write")
			}
		}()
		return start()
	})
	if err := Submit(ctx, "m", func() error { written = true; return nil }); err != nil || !called.Load() {
		t.Fatalf("submit = %v, called = %t", err, called.Load())
	}
	<-changed
}

func TestSubmitDoesNotHoldTheGuardDuringABlockedWrite(t *testing.T) {
	broken := errors.New("broken pipe")
	for _, failure := range []error{nil, broken} {
		ctx, called := TrackCall(context.Background())
		released, release := make(chan struct{}), make(chan struct{})
		ctx = Guard(ctx, func(start func() error) error {
			defer close(released)
			return start()
		})
		done := make(chan error, 1)
		go func() { done <- Submit(ctx, "m", func() error { <-release; return failure }) }()
		select {
		case <-released:
		case <-time.After(5 * time.Second):
			t.Fatal("the guard waits for the blocked write")
		}
		select {
		case err := <-done:
			t.Fatalf("submit returned before its write: %v", err)
		default:
		}
		close(release)
		if err := <-done; !errors.Is(err, failure) || called.Load() != (failure == nil) {
			t.Fatalf("submit = %v, called = %t", err, called.Load())
		}
	}
}

func TestSubmitRefusesInsideTheGuard(t *testing.T) {
	refused := errors.New("model is paused")
	for name, tc := range map[string]struct {
		cancel bool
		check  error
		want   error
	}{"canceled": {cancel: true, want: context.Canceled}, "model": {check: refused, want: refused}} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx, called := TrackCall(ctx)
			ctx = Guard(ctx, func(start func() error) error {
				if tc.cancel {
					cancel()
				}
				return start()
			})
			ctx = CheckModel(ctx, func(model string) error {
				if model != "verified" {
					t.Errorf("checked model %q", model)
				}
				return tc.check
			})
			err := Submit(ctx, "verified", func() error { t.Error("the refused call was sent"); return nil })
			if !errors.Is(err, tc.want) || called.Load() {
				t.Fatalf("submit = %v, called = %t", err, called.Load())
			}
		})
	}
}
