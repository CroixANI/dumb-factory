package hostcmd

import (
	"os/exec"
	"sync"
)

type ProcessTree struct {
	cmd     *exec.Cmd
	mu      sync.Mutex
	job     processJob
	started bool
	killed  bool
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
	if err := t.cmd.Start(); err != nil {
		job.close()
		return err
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

func (t *ProcessTree) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.job.close()
	t.job = processJob{}
}
