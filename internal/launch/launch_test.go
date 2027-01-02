package launch

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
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
	missing := filepath.Join(t.TempDir(), "missing.exe")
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

func TestStartRefusesAnEndedContext(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	for _, tc := range []struct {
		name string
		cmd  *exec.Cmd
	}{
		{"existing program", exec.Command(os.Args[0], "-test.run=^$")},
		{"missing program", exec.Command(missing)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			starts, guards := 0, 0
			ctx, attempt := Track(context.Background(), func() { starts++ })
			ctx = Guard(ctx, func(start func() error) error {
				guards++
				return start()
			})
			ctx, cancel := context.WithCancel(ctx)
			cancel()
			err := Start(ctx, fakeProcess{cmd: tc.cmd})
			early := Failed(ctx, err)
			if !errors.Is(err, context.Canceled) || tc.cmd.Process != nil || starts != 0 || guards != 1 || !early || !errors.Is(attempt.FailureBeforeStart(), context.Canceled) {
				t.Fatalf("err = %v, spawned = %t, starts = %d, guards = %d, before start = %t", err, tc.cmd.Process != nil, starts, guards, early)
			}
		})
	}
}

func TestStartReleasesThePipesOfAProcessThatNeverStarted(t *testing.T) {
	refused := errors.New("refused")
	missing := filepath.Join(t.TempDir(), "missing")
	for _, tc := range []struct {
		name    string
		program string
		guard   func(cancel context.CancelFunc, start func() error) error
		want    error
	}{
		{"canceled inside the guard", os.Args[0], func(cancel context.CancelFunc, start func() error) error { cancel(); return start() }, context.Canceled},
		{"missing program canceled inside the guard", missing, func(cancel context.CancelFunc, start func() error) error { cancel(); return start() }, context.Canceled},
		{"refused by the guard", os.Args[0], func(context.CancelFunc, func() error) error { return refused }, refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx = Guard(ctx, func(start func() error) error { return tc.guard(cancel, start) })
			cmd := exec.Command(tc.program, "-test.run=^$")
			if _, err := cmd.StdinPipe(); err != nil {
				t.Fatal(err)
			}
			if _, err := cmd.StdoutPipe(); err != nil {
				t.Fatal(err)
			}
			if err := Start(ctx, fakeProcess{cmd: cmd}); !errors.Is(err, tc.want) || cmd.Process != nil {
				t.Fatalf("err = %v, spawned = %t", err, cmd.Process != nil)
			}
			for name, end := range map[string]any{"input": cmd.Stdin, "output": cmd.Stdout} {
				if err := end.(io.Closer).Close(); !errors.Is(err, os.ErrClosed) {
					t.Errorf("child %s pipe was left open: %v", name, err)
				}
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
