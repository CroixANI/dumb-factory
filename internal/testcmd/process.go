package testcmd

import (
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"testing"
	"time"
)

const (
	heartbeatArg     = "testcmd-heartbeat"
	heartbeatPeriod  = 10 * time.Millisecond
	heartbeatQuiet   = 250 * time.Millisecond
	processLifetime  = time.Minute
	processDeadline  = 30 * time.Second
	foregroundEnv    = "TESTCMD_FOREGROUND_GROUP"
	interruptGrace   = time.Second
	interruptTimeout = 10 * time.Second
)

func runBuiltin(c Command) bool {
	if len(c.Args) == 2 && c.Args[0] == heartbeatArg {
		for deadline := time.Now().Add(processLifetime); time.Now().Before(deadline); time.Sleep(heartbeatPeriod) {
			Append(c.Args[1], ".")
		}
		return true
	}
	return false
}

func (c Command) StartHeartbeat(path string) {
	child := exec.Command(c.Path, heartbeatArg, path)
	Must(child.Start())
	Must(child.Process.Release())
}

func AwaitHeartbeat(t testing.TB, path string) {
	t.Helper()
	for deadline := time.Now().Add(processDeadline); heartbeatSize(path) == 0; time.Sleep(heartbeatPeriod) {
		if time.Now().After(deadline) {
			t.Fatal("the child process did not start")
		}
	}
}

func AssertHeartbeatStopped(t testing.TB, path string) {
	t.Helper()
	size := heartbeatSize(path)
	for deadline := time.Now().Add(processDeadline); ; size = heartbeatSize(path) {
		time.Sleep(heartbeatQuiet)
		if heartbeatSize(path) == size {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the child process kept running")
		}
	}
}

func heartbeatSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

func AwaitFile(t testing.TB, path string) {
	t.Helper()
	for deadline := time.Now().Add(processDeadline); !Exists(path); time.Sleep(heartbeatPeriod) {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not appear", path)
		}
	}
}

func InForegroundGroup(t *testing.T, factory func(interrupt func())) {
	t.Helper()
	if os.Getenv(foregroundEnv) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
		cmd.Env = append(os.Environ(), foregroundEnv+"=1")
		newForegroundGroup(cmd)
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()) {
			t.Fatalf("factory in its own foreground group: %v\n%s", err, out)
		}
		return
	}
	received := make(chan os.Signal, 1)
	signal.Notify(received, os.Interrupt)
	defer signal.Stop(received)
	factory(func() {
		t.Helper()
		if err := interruptForegroundGroup(); err != nil {
			t.Fatalf("interrupt the foreground group: %v", err)
		}
		select {
		case <-received:
		case <-time.After(interruptTimeout):
			t.Fatal("the factory did not receive the interrupt")
		}
		time.Sleep(interruptGrace)
	})
}
