package launch

import (
	"context"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"
)

const submitWait = 100 * time.Millisecond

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

type callKey struct{}

func TrackCall(ctx context.Context) (context.Context, *atomic.Bool) {
	called := new(atomic.Bool)
	return context.WithValue(ctx, callKey{}, called), called
}

func Called(ctx context.Context) {
	if called, _ := ctx.Value(callKey{}).(*atomic.Bool); called != nil {
		called.Store(true)
	}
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

type modelKey struct{}

func CheckModel(ctx context.Context, check func(model string) error) context.Context {
	return context.WithValue(ctx, modelKey{}, check)
}

func checkModel(ctx context.Context, model string) error {
	if check, _ := ctx.Value(modelKey{}).(func(string) error); check != nil {
		return check(model)
	}
	return nil
}

func Submit(ctx context.Context, model string, send func() error) error {
	sent := make(chan error, 1)
	err := Admit(ctx, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := checkModel(ctx, model); err != nil {
			return err
		}
		startWithin(submitWait, send, sent)
		return nil
	})
	if err != nil {
		return err
	}
	if err := <-sent; err != nil {
		return err
	}
	Called(ctx)
	return nil
}

func startWithin(wait time.Duration, send func() error, sent chan<- error) {
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		sent <- send()
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-finished:
	case <-timer.C:
	}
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
	err := StartSession(ctx, process)
	if process.Command().Process != nil {
		Called(ctx)
	}
	return err
}

func StartSession(ctx context.Context, process Process) error {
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
