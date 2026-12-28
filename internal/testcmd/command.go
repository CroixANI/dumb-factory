package testcmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type Command struct {
	Mode string
	Data []string
	Path string
	Args []string
}

func Install(t testing.TB, path, mode string, data ...string) string {
	t.Helper()
	if runtime.GOOS == "windows" && !strings.HasSuffix(path, ".exe") {
		path += ".exe"
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if Exists(path + ".fixture") {
		if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	if err = os.Link(exe, path); err != nil {
		src, err := os.Open(exe)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = src.Close() }()
		dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(dst, src)
		closeErr := dst.Close()
		if err != nil {
			t.Fatal(err)
		}
		if closeErr != nil {
			t.Fatal(closeErr)
		}
	}
	b, err := json.Marshal(Command{Mode: mode, Data: data})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path+".fixture", b, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func Dispatch(run func(Command) int) {
	path, err := os.Executable()
	if err != nil {
		panic(err)
	}
	b, err := os.ReadFile(path + ".fixture")
	if os.IsNotExist(err) {
		Must(os.Setenv("GORACE", strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0")))
		return
	}
	Must(err)
	var c Command
	Must(json.Unmarshal(b, &c))
	c.Path = path
	c.Args = os.Args[1:]
	if runBuiltin(c) {
		os.Exit(0)
	}
	switch c.Mode {
	case "fail":
		os.Exit(7)
	case "touch":
		Write(c.Data[0], "")
		os.Exit(0)
	}
	os.Exit(run(c))
}

func Must(err error) {
	if err != nil {
		panic(err)
	}
}

func Write(path, data string) { Must(os.WriteFile(path, []byte(data), 0600)) }

func Append(path, data string) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	Must(err)
	_, err = f.WriteString(data)
	Must(err)
	Must(f.Close())
}

func Read(path string) string {
	b, err := os.ReadFile(path)
	Must(err)
	return string(b)
}

func Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (c Command) Arg(i int) string {
	if i >= len(c.Args) {
		return ""
	}
	return c.Args[i]
}

func (c Command) Option(key string) string {
	for i, a := range c.Args {
		if a == key {
			return c.Arg(i + 1)
		}
	}
	return ""
}

func (c Command) Dir() string { return filepath.Dir(c.Path) }

func (c Command) File(name string) string { return filepath.Join(c.Dir(), name) }

func (c Command) Input() string {
	b, err := io.ReadAll(os.Stdin)
	Must(err)
	return string(b)
}

func Run(binary string, args ...string) int {
	cmd := exec.Command(binary, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if cmd.ProcessState != nil {
			return cmd.ProcessState.ExitCode()
		}
		fmt.Fprintln(os.Stderr, err)
		return 127
	}
	return 0
}
