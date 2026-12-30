package factory

import "sync/atomic"

const maxLaunchFailures = 3

type launchFailures struct {
	consecutive atomic.Int32
	stopped     bool
}

func (f *launchFailures) reset() { f.consecutive.Store(0) }

func (f *launchFailures) record() (stoppedNow bool) {
	if f.consecutive.Add(1) < maxLaunchFailures || f.stopped {
		return false
	}
	f.stopped = true
	return true
}
