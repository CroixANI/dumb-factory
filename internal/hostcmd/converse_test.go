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
	"testing"
	"time"
)

func readLine(out io.Reader) (string, error) { return bufio.NewReader(out).ReadString('\n') }

func TestConverseAnswersWhileInputStaysOpen(t *testing.T) {
	var answer string
	err := Converse(context.Background(), helperOpts("answer", time.Minute), func(in io.Writer, out io.Reader) (err error) {
		if _, err = fmt.Fprintln(in, "question"); err == nil {
			answer, err = readLine(out)
		}
		return err
	}, os.Args[0])
	if err != nil || answer != "answer to question\n" {
		t.Fatalf("answer = %q, %v", answer, err)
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
	if err := Converse(context.Background(), Options{}, talk, filepath.Join(t.TempDir(), "missing")); !errors.Is(err, fs.ErrNotExist) {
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
