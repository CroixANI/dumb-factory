//go:build linux || darwin

package hostcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

const lockEnv = "HOSTCMD_TEST_LOCK"

func runLockHelper(mode string) {
	switch mode {
	case "parent-of-lock":
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), helperEnv+"=lock")
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			os.Exit(4)
		}
	case "lock":
		if _, err := lockFile(os.Getenv(lockEnv)); err != nil {
			os.Exit(4)
		}
		fmt.Println("locked")
	default:
		return
	}
	time.Sleep(time.Minute)
	os.Exit(0)
}

func lockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	return f, syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
}

func TestConverseLeavesNoChildProcess(t *testing.T) {
	stopped := errors.New("stopped")
	for name, tc := range map[string]struct{ cancel, fail bool }{
		"program ignores the end of its input": {},
		"failed conversation":                  {fail: true},
		"cancellation":                         {cancel: true},
	} {
		t.Run(name, func(t *testing.T) {
			lock := filepath.Join(t.TempDir(), "lock")
			opts := helperOpts("parent-of-lock", time.Hour)
			opts.Env = append(opts.Env, lockEnv+"="+lock)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			start := time.Now()
			err := Converse(ctx, opts, func(_ io.Writer, out io.Reader) error {
				line, err := readLine(out)
				if err != nil || line != "locked\n" {
					t.Errorf("child = %q, %v", line, err)
				}
				if tc.cancel {
					cancel()
					_, err = io.Copy(io.Discard, out)
					return errors.Join(stopped, err)
				}
				if tc.fail {
					return stopped
				}
				return nil
			}, os.Args[0])
			if errors.Is(err, stopped) != (tc.cancel || tc.fail) || errors.Is(err, context.Canceled) != tc.cancel {
				t.Errorf("err = %v", err)
			}
			f, err := lockFile(lock)
			if err != nil {
				t.Fatal(err)
			}
			_ = f.Close()
			if elapsed := time.Since(start); elapsed > 30*time.Second {
				t.Errorf("the child kept running for %s", elapsed)
			}
		})
	}
}
