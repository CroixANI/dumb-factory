package hostcmd

import (
	"errors"
	"os/exec"
	"sync"
	"time"
)

const survivorPoll = 10 * time.Millisecond

var ErrSurvivors = errors.New("processes survived the process tree termination")

type ProcessTree struct {
	cmd          *exec.Cmd
	mu           sync.Mutex
	job          processJob
	started      bool
	killed       bool
	beforeAttach func()
}

func NewProcessTree(cmd *exec.Cmd) *ProcessTree {
	isolateProcessGroup(cmd)
	tree := &ProcessTree{cmd: cmd}
	if cmd.Cancel != nil {
		cmd.Cancel = tree.Kill
	}
	return tree
}

func (t *ProcessTree) Command() *exec.Cmd { return t.cmd }

func (t *ProcessTree) Start() error {
	job, err := newProcessJob()
	if err != nil {
		return err
	}
	startSuspended(t.cmd)
	if err := t.cmd.Start(); err != nil {
		job.close()
		return err
	}
	if t.beforeAttach != nil {
		t.beforeAttach()
	}
	if err := t.attach(job); err != nil {
		job.close()
		_ = t.cmd.Process.Kill()
		_ = t.cmd.Wait()
		return err
	}
	return nil
}

func (t *ProcessTree) attach(job processJob) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := job.assign(t.cmd.Process.Pid); err != nil {
		return err
	}
	t.job, t.started = job, true
	if t.killed {
		_ = t.terminate()
	}
	return nil
}

func (t *ProcessTree) Run() error {
	if err := t.Start(); err != nil {
		return err
	}
	defer t.Close()
	return t.cmd.Wait()
}

func (t *ProcessTree) Kill() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.killed = true
	if !t.started {
		return t.cmd.Process.Kill()
	}
	return t.terminate()
}

func (t *ProcessTree) Stop(limit time.Duration) error {
	if err := t.terminateTree(); err != nil {
		return err
	}
	for deadline := time.Now().Add(limit); ; time.Sleep(survivorPoll) {
		alive, err := t.hasSurvivors()
		switch {
		case err != nil:
			return err
		case !alive:
			return nil
		case time.Now().After(deadline):
			return ErrSurvivors
		}
	}
}

func (t *ProcessTree) terminateTree() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.killed = true
	if !t.started {
		return nil
	}
	return t.terminateDescendants()
}

func (t *ProcessTree) hasSurvivors() (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.started {
		return false, nil
	}
	return t.survivors()
}

func (t *ProcessTree) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.job.close()
	t.job = processJob{}
}
