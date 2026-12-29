package shutdown

import (
	"context"
	"errors"
	"sync"
	"time"
)

type StoppedError struct{}

func (StoppedError) Error() string { return "stopped by shutdown" }

func (StoppedError) Is(target error) bool { return target == context.Canceled }

var ErrStopped error = StoppedError{}

func IsStopped(err error) bool {
	var stopped StoppedError
	return errors.As(err, &stopped)
}

type controllerKey struct{}

type Controller struct {
	mu               sync.Mutex
	stopping         bool
	execution        context.Context
	cancelExecution  context.CancelCauseFunc
	scheduling       context.Context
	cancelScheduling context.CancelCauseFunc
	onStop           map[*func()]struct{}
}

func New(parent context.Context) *Controller {
	c := &Controller{}
	c.execution, c.cancelExecution = context.WithCancelCause(context.WithValue(parent, controllerKey{}, c))
	c.scheduling, c.cancelScheduling = context.WithCancelCause(c.execution)
	return c
}

func (c *Controller) Execution() context.Context { return c.execution }

func (c *Controller) Scheduling() context.Context { return c.scheduling }

func (c *Controller) Stop() bool {
	c.mu.Lock()
	first := !c.stopping
	c.stopping = true
	listeners := c.onStop
	c.onStop = nil
	c.mu.Unlock()
	for listener := range listeners {
		(*listener)()
	}
	c.cancelScheduling(ErrStopped)
	return first
}

func (c *Controller) OnStop(f func()) func() {
	c.mu.Lock()
	if c.closed() {
		c.mu.Unlock()
		f()
		return func() {}
	}
	if c.onStop == nil {
		c.onStop = make(map[*func()]struct{})
	}
	c.onStop[&f] = struct{}{}
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		delete(c.onStop, &f)
		c.mu.Unlock()
	}
}

func (c *Controller) Force() {
	c.Stop()
	c.cancelExecution(ErrStopped)
}

func (c *Controller) Stopping() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed()
}

func (c *Controller) closed() bool {
	return c.stopping || c.execution.Err() != nil
}

func (c *Controller) admit() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed() {
		return ErrStopped
	}
	return nil
}

func From(ctx context.Context) *Controller {
	c, _ := ctx.Value(controllerKey{}).(*Controller)
	return c
}

func Admit(ctx context.Context) error {
	if c := From(ctx); c != nil {
		return c.admit()
	}
	return nil
}

func SchedulingStopped(ctx context.Context) bool {
	c := From(ctx)
	return c != nil && c.scheduling.Err() != nil
}

func Forced(ctx context.Context) bool {
	c := From(ctx)
	return c != nil && c.execution.Err() != nil
}

func Done(ctx context.Context) <-chan struct{} {
	if c := From(ctx); c != nil {
		return c.scheduling.Done()
	}
	return nil
}

func WaitContext(ctx context.Context) (context.Context, context.CancelFunc) {
	c := From(ctx)
	if c == nil {
		return context.WithCancel(ctx)
	}
	wait, cancel := context.WithCancelCause(ctx)
	if c.scheduling.Err() != nil {
		cancel(ErrStopped)
	}
	stop := context.AfterFunc(c.scheduling, func() { cancel(ErrStopped) })
	return wait, func() {
		stop()
		cancel(context.Canceled)
	}
}

func Sleep(ctx context.Context, d time.Duration) error {
	if d > 0 {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-Done(ctx):
		case <-timer.C:
			return nil
		}
	}
	return WaitErr(ctx)
}

func WaitErr(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if SchedulingStopped(ctx) {
		return ErrStopped
	}
	return nil
}
