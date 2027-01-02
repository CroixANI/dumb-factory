package launch

import (
	"context"
	"os/exec"
	"sync"
)

type attemptKey struct{}

type Attempt struct {
	parent  *Attempt
	onStart func()
	mu      sync.Mutex
	started bool
	failure error
}

func Track(ctx context.Context, onStart func()) (context.Context, *Attempt) {
	attempt := &Attempt{parent: fromContext(ctx), onStart: onStart}
	return context.WithValue(ctx, attemptKey{}, attempt), attempt
}

type guardKey struct{}

func Guard(ctx context.Context, guard func(start func() error) error) context.Context {
	if outer := guardFrom(ctx); outer != nil {
		inner := guard
		guard = func(start func() error) error {
			return outer(func() error { return inner(start) })
		}
	}
	return context.WithValue(ctx, guardKey{}, guard)
}

func guardFrom(ctx context.Context) func(func() error) error {
	guard, _ := ctx.Value(guardKey{}).(func(func() error) error)
	return guard
}

type Process interface {
	Command() *exec.Cmd
	Start() error
}

func Admit(ctx context.Context, start func() error) error {
	if guard := guardFrom(ctx); guard != nil {
		return guard(start)
	}
	return start()
}

func Start(ctx context.Context, process Process) error {
	err := Admit(ctx, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return process.Start()
	})
	cmd := process.Command()
	if cmd.Process != nil {
		Started(ctx)
	} else if err != nil {
		releaseUnstarted(cmd, err)
	}
	return err
}

func releaseUnstarted(cmd *exec.Cmd, err error) {
	if cmd.Err == nil {
		cmd.Err = err
	}
	_ = cmd.Start()
}

func Started(ctx context.Context) {
	for attempt := fromContext(ctx); attempt != nil; attempt = attempt.parent {
		attempt.mu.Lock()
		attempt.started = true
		attempt.mu.Unlock()
		if attempt.onStart != nil {
			attempt.onStart()
		}
	}
}

func Failed(ctx context.Context, err error) (beforeStart bool) {
	attempt := fromContext(ctx)
	if attempt == nil {
		return false
	}
	attempt.mu.Lock()
	defer attempt.mu.Unlock()
	if attempt.started {
		return false
	}
	attempt.failure = err
	return true
}

func (a *Attempt) FailureBeforeStart() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.started {
		return nil
	}
	return a.failure
}

func fromContext(ctx context.Context) *Attempt {
	attempt, _ := ctx.Value(attemptKey{}).(*Attempt)
	return attempt
}
