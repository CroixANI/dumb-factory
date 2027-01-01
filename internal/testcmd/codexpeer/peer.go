package codexpeer

import (
	"bufio"
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"reflect"
	"slices"
	"testing"

	"dumb-factory/internal/testcmd"
)

const (
	Mode       = "codex-app-server"
	Version    = "0.177.3"
	FromClient = "client"
	FromServer = "server"

	maxFrame     = 1 << 20
	exchangeFile = "exchange.jsonl"
)

//go:embed testdata
var fixtures embed.FS

type Step struct {
	From   string          `json:"from"`
	Schema string          `json:"schema,omitempty"`
	Frame  json.RawMessage `json:"frame"`
}

func Install(t testing.TB, path, version string) string {
	t.Helper()
	return testcmd.Install(t, path, Mode, version)
}

func Run(c testcmd.Command) int {
	if len(c.Data) != 1 {
		fmt.Fprintln(os.Stderr, "the Codex peer needs one CLI version")
		return 2
	}
	if err := Serve(c.Data[0], c.Args, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func Exchange(version string) ([]Step, error) {
	data, err := fixtures.ReadFile(path.Join("testdata", version, exchangeFile))
	if err != nil {
		return nil, fmt.Errorf("no Codex fixture for CLI %q: %w", version, err)
	}
	var steps []Step
	for i, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var step Step
		if err := json.Unmarshal(line, &step); err != nil {
			return nil, fmt.Errorf("step %d: %w", i+1, err)
		}
		if step.From != FromClient && step.From != FromServer {
			return nil, fmt.Errorf("step %d: unknown sender %q", i+1, step.From)
		}
		var frame bytes.Buffer
		if err := json.Compact(&frame, step.Frame); err != nil {
			return nil, fmt.Errorf("step %d: %w", i+1, err)
		}
		step.Frame = frame.Bytes()
		steps = append(steps, step)
	}
	return steps, nil
}

func Serve(version string, args []string, in io.Reader, out io.Writer) error {
	steps, err := Exchange(version)
	if err != nil {
		return err
	}
	if slices.Equal(args, []string{"--version"}) {
		_, err = fmt.Fprintf(out, "codex-cli %s\n", version)
		return err
	}
	if _, ok := Overrides(args); !ok {
		return fmt.Errorf("unsupported arguments %q", args)
	}
	frames := bufio.NewScanner(in)
	frames.Buffer(nil, maxFrame)
	for i, step := range steps {
		if step.From == FromServer {
			if _, err := out.Write(append(slices.Clip(step.Frame), '\n')); err != nil {
				return fmt.Errorf("step %d: %w", i+1, err)
			}
			continue
		}
		if !frames.Scan() {
			return fmt.Errorf("step %d: client input ended: %w", i+1, errors.Join(frames.Err(), io.ErrUnexpectedEOF))
		}
		if !SameJSON(frames.Bytes(), step.Frame) {
			return fmt.Errorf("step %d: unexpected client frame", i+1)
		}
	}
	if frames.Scan() {
		return errors.New("unexpected client frame after the exchange")
	}
	return frames.Err()
}

func Overrides(args []string) ([]string, bool) {
	if len(args) == 0 || args[len(args)-1] != "app-server" || len(args)%2 == 0 {
		return nil, false
	}
	var overrides []string
	for i := 0; i < len(args)-1; i += 2 {
		if args[i] != "-c" || args[i+1] == "" {
			return nil, false
		}
		overrides = append(overrides, args[i+1])
	}
	return overrides, true
}

func SameJSON(a, b []byte) bool {
	left, errLeft := decode(a)
	right, errRight := decode(b)
	return errLeft == nil && errRight == nil && reflect.DeepEqual(left, right)
}

func decode(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing data")
	}
	return value, nil
}
