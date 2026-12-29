package shutdown

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type valueKey struct{}

func refused(t *testing.T, err error) {
	t.Helper()
	if !IsStopped(err) || !errors.Is(err, ErrStopped) || !errors.Is(err, context.Canceled) {
		t.Fatalf("admission error = %v, want stopped by shutdown", err)
	}
}

func TestAdmissionWithoutController(t *testing.T) {
	ctx := context.WithValue(context.Background(), valueKey{}, "trace")
	if err := Admit(ctx); err != nil {
		t.Fatalf("admission without controller = %v", err)
	}
	if SchedulingStopped(ctx) || Done(ctx) != nil || From(ctx) != nil {
		t.Fatal("context without controller reports a shutdown")
	}
	if err := Sleep(ctx, time.Millisecond); err != nil {
		t.Fatalf("sleep without controller = %v", err)
	}
}

func TestAdmissionBeforeStep(t *testing.T) {
	c := New(context.Background())
	turn := context.WithValue(c.Execution(), valueKey{}, "turn")
	admitted := make(chan error)
	stepped := make(chan struct{})
	go func() {
		admitted <- Admit(turn)
		<-stepped
		admitted <- Admit(turn)
	}()
	if err := <-admitted; err != nil {
		t.Fatalf("turn admitted before the step was refused: %v", err)
	}
	if !c.Stop() {
		t.Fatal("first step was not reported as first")
	}
	close(stepped)
	refused(t, <-admitted)
	if turn.Err() != nil || c.Execution().Err() != nil {
		t.Fatal("first step canceled the admitted turn")
	}
	if c.Scheduling().Err() == nil || !errors.Is(context.Cause(c.Scheduling()), ErrStopped) {
		t.Fatalf("scheduling cause = %v, want stopped", context.Cause(c.Scheduling()))
	}
}

func TestOnStopRunsBeforeSchedulingEnds(t *testing.T) {
	c := New(context.Background())
	calls := 0
	c.OnStop(func() {
		calls++
		if c.Scheduling().Err() != nil {
			t.Error("scheduling ended before the listener ran")
		}
	})
	c.Stop()
	c.Force()
	if calls != 1 {
		t.Errorf("listener ran %d times, want once", calls)
	}
}

func TestOnStopRunsLateListenerImmediately(t *testing.T) {
	c := New(context.Background())
	c.Stop()
	called := false
	unregister := c.OnStop(func() { called = true })
	if !called {
		t.Error("late listener did not run during registration")
	}
	unregister()
}

func TestOnStopSkipsUnregisteredListener(t *testing.T) {
	c := New(context.Background())
	unregister := c.OnStop(func() { t.Error("unregistered listener ran") })
	unregister()
	c.Stop()
}

func TestAdmissionAfterStep(t *testing.T) {
	c := New(context.Background())
	stepped := make(chan struct{})
	admitted := make(chan error)
	go func() {
		<-stepped
		admitted <- Admit(c.Execution())
	}()
	c.Stop()
	close(stepped)
	refused(t, <-admitted)
	refused(t, Admit(c.Scheduling()))
}

func TestConcurrentAdmissionIsSerializedWithStep(t *testing.T) {
	const turns = 64
	c := New(context.Background())
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < turns; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			turn := c.Execution()
			err := Admit(turn)
			if err != nil && !IsStopped(err) {
				t.Errorf("admission error = %v, want stopped by shutdown", err)
			}
			if err == nil && turn.Err() != nil {
				t.Errorf("admitted turn was canceled: %v", turn.Err())
			}
		}()
	}
	stopped := make(chan bool)
	go func() {
		<-start
		stopped <- c.Stop()
	}()
	close(start)
	if !<-stopped {
		t.Fatal("concurrent step was not the first")
	}
	wg.Wait()
	if err := Admit(c.Execution()); err == nil {
		t.Fatal("turn admitted after the step returned")
	}
	if c.Execution().Err() != nil {
		t.Fatal("first step canceled execution")
	}
}

func TestRepeatedStepsAndForcedCancellation(t *testing.T) {
	c := New(context.WithValue(context.Background(), valueKey{}, "trace"))
	turn := c.Execution()
	if err := Admit(turn); err != nil {
		t.Fatal(err)
	}
	if !c.Stop() || c.Stop() || !c.Stopping() {
		t.Fatal("repeated first steps are not idempotent")
	}
	if turn.Err() != nil {
		t.Fatal("repeated first step canceled the admitted turn")
	}
	c.Force()
	c.Force()
	if !errors.Is(turn.Err(), context.Canceled) || !errors.Is(context.Cause(turn), ErrStopped) {
		t.Fatalf("forced turn = %v (%v), want canceled by shutdown", turn.Err(), context.Cause(turn))
	}
	if c.Stop() {
		t.Fatal("step after forced cancellation was reported as first")
	}
	if turn.Value(valueKey{}) != "trace" {
		t.Fatal("execution context lost its values")
	}
	refused(t, Admit(c.Execution()))
}

func TestForceWithoutFirstStep(t *testing.T) {
	c := New(context.Background())
	c.Force()
	if !c.Stopping() || c.Scheduling().Err() == nil || c.Execution().Err() == nil {
		t.Fatal("forced cancellation left a context running")
	}
	refused(t, Admit(c.Execution()))
}

func TestParentCancellationRefusesAdmission(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	c := New(parent)
	cancel()
	if c.Execution().Err() == nil || c.Scheduling().Err() == nil {
		t.Fatal("parent cancellation did not reach the controller contexts")
	}
	refused(t, Admit(c.Execution()))
}

func TestWaitContextEndsOnStepAndKeepsValues(t *testing.T) {
	c := New(context.Background())
	ctx := context.WithValue(c.Execution(), valueKey{}, "round")
	wait, stop := WaitContext(ctx)
	defer stop()
	if wait.Value(valueKey{}) != "round" {
		t.Fatal("wait context lost the execution values")
	}
	c.Stop()
	select {
	case <-wait.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("wait did not end on the first step")
	}
	if !errors.Is(context.Cause(wait), ErrStopped) || ctx.Err() != nil {
		t.Fatalf("wait cause = %v, execution = %v", context.Cause(wait), ctx.Err())
	}
	late, stopLate := WaitContext(ctx)
	defer stopLate()
	if late.Err() == nil || !errors.Is(WaitErr(ctx), ErrStopped) {
		t.Fatal("wait started after the step did not end at once")
	}
}

func TestWaitContextRelease(t *testing.T) {
	c := New(context.Background())
	wait, stop := WaitContext(c.Execution())
	stop()
	if wait.Err() == nil {
		t.Fatal("released wait context is still running")
	}
	if c.Stopping() || WaitErr(c.Execution()) != nil {
		t.Fatal("released wait reported a shutdown")
	}
}

func TestForcedOnlyAfterSecondStep(t *testing.T) {
	plain, cancel := context.WithCancel(context.Background())
	cancel()
	if Forced(plain) {
		t.Fatal("a canceled context without a controller reports a forced stop")
	}
	c := New(context.Background())
	turn := context.WithValue(c.Execution(), valueKey{}, "turn")
	c.Stop()
	if Forced(turn) {
		t.Fatal("the first step reports a forced stop")
	}
	c.Force()
	if !Forced(turn) || !Forced(c.Scheduling()) {
		t.Fatal("the second step does not report a forced stop")
	}
}

func TestSleepEndsOnStep(t *testing.T) {
	c := New(context.Background())
	if err := Sleep(c.Execution(), time.Millisecond); err != nil {
		t.Fatalf("short sleep = %v", err)
	}
	done := make(chan error)
	go func() { done <- Sleep(c.Execution(), time.Hour) }()
	c.Stop()
	select {
	case err := <-done:
		refused(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("sleep did not end on the first step")
	}
	refused(t, Sleep(c.Execution(), 0))
	c.Force()
	if err := Sleep(c.Execution(), time.Hour); !errors.Is(err, context.Canceled) || IsStopped(err) {
		t.Fatalf("sleep after forced cancellation = %v, want the context error", err)
	}
}
