package hostcmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/testcmd"
)

func readLine(out io.Reader) (string, error) { return bufio.NewReader(out).ReadString('\n') }

func TestConverseAnswersWhileInputStaysOpen(t *testing.T) {
	var answer string
	finished := filepath.Join(t.TempDir(), "finished")
	opts := helperOpts("answer", time.Minute)
	opts.WaitDelay = time.Minute
	opts.Env = append(opts.Env, finishedEnv+"="+finished)
	err := Converse(context.Background(), opts, func(in io.Writer, out io.Reader) (err error) {
		if _, err = fmt.Fprintln(in, "question"); err == nil {
			answer, err = readLine(out)
		}
		return err
	}, os.Args[0])
	if err != nil || answer != "answer to question\n" {
		t.Fatalf("answer = %q, %v", answer, err)
	}
	if _, err := os.Stat(finished); err != nil {
		t.Errorf("the program had no time to finish: %v", err)
	}
}

func TestConverseCollectsStandardErrorOfAFailedProgram(t *testing.T) {
	var diagnostics strings.Builder
	opts := helperOpts("fail", time.Minute)
	opts.ConverseStderr = &diagnostics
	failed := errors.New("failed conversation")
	err := Converse(context.Background(), opts, func(_ io.Writer, out io.Reader) error {
		_, err := io.Copy(io.Discard, out)
		return errors.Join(failed, err)
	}, os.Args[0])
	if !errors.Is(err, failed) || !strings.Contains(diagnostics.String(), "boom") {
		t.Errorf("err = %v, standard error = %q", err, diagnostics.String())
	}
}

func TestConverseDoesNotWaitForADetachedProcessThatHoldsStandardError(t *testing.T) {
	dir := t.TempDir()
	release, released := filepath.Join(dir, "release"), filepath.Join(dir, "released")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program := testcmd.Install(t, filepath.Join(dir, "program"), "start-holder", self)
	var diagnostics strings.Builder
	opts := helperOpts("", time.Hour)
	opts.Env = append(opts.Env, releaseEnv+"="+release, releasedEnv+"="+released)
	opts.ConverseStderr = &diagnostics
	t.Cleanup(func() { testcmd.Write(release, "") })
	begin := time.Now()
	err = Converse(context.Background(), opts, func(_ io.Writer, out io.Reader) error {
		_, err := readLine(out)
		return err
	}, program)
	if elapsed := time.Since(begin); err != nil || elapsed > holderLifetime/2 || !strings.Contains(diagnostics.String(), "boom") {
		t.Fatalf("err = %v after %s, standard error = %q", err, elapsed, diagnostics.String())
	}
	testcmd.Write(release, "")
	for deadline := time.Now().Add(holderLifetime / 2); !testcmd.Exists(released); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the detached process did not outlive the conversation")
		}
	}
}

func TestConverseStopsAFloodAfterAFailedConversation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	opts := helperOpts("flood", time.Hour)
	opts.WaitDelay = time.Hour
	failed := errors.New("failed conversation")
	err := Converse(ctx, opts, func(_ io.Writer, out io.Reader) error {
		_, err := readLine(out)
		return errors.Join(failed, err)
	}, os.Args[0])
	if !errors.Is(err, failed) || ctx.Err() != nil {
		t.Errorf("err = %v, %v, want only the failed conversation", err, ctx.Err())
	}
}

func TestConverseStopsAStalledProgram(t *testing.T) {
	read := func(_ io.Writer, out io.Reader) error {
		_, err := readLine(out)
		return err
	}
	if err := Converse(context.Background(), helperOpts("stall", 100*time.Millisecond), read, os.Args[0]); !errors.Is(err, ErrTimeout) {
		t.Errorf("err = %v, want ErrTimeout", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	err := Converse(ctx, helperOpts("stall", time.Hour), func(in io.Writer, out io.Reader) error {
		cancel()
		return read(in, out)
	}, os.Args[0])
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrTimeout) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestConverseReportsAMissingProgram(t *testing.T) {
	talk := func(io.Writer, io.Reader) error {
		t.Error("talked to a program that did not start")
		return nil
	}
	if err := Converse(context.Background(), Options{}, talk, filepath.Join(t.TempDir(), "missing.exe")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v, want fs.ErrNotExist", err)
	}
	if err := Converse(context.Background(), Options{}, talk, "dumb-factory-missing-program"); !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("err = %v, want exec.ErrNotFound", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Converse(ctx, Options{}, talk, os.Args[0]); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}
