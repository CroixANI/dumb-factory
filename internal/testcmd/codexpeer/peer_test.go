package codexpeer

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/testcmd"
)

func TestMain(m *testing.M) {
	testcmd.Dispatch(Run)
	os.Exit(m.Run())
}

type session struct {
	t      *testing.T
	cmd    *exec.Cmd
	input  io.WriteCloser
	output *bufio.Scanner
	stderr bytes.Buffer
}

func startPeer(t *testing.T, version string, args ...string) *session {
	t.Helper()
	s := &session{t: t, cmd: exec.Command(Install(t, filepath.Join(t.TempDir(), "codex"), version), args...)}
	s.cmd.Stderr = &s.stderr
	var err error
	if s.input, err = s.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := s.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	s.output = bufio.NewScanner(stdout)
	s.output.Buffer(nil, maxFrame)
	if err = s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *session) send(frame []byte) {
	s.t.Helper()
	if _, err := s.input.Write(append(slices.Clip(frame), '\n')); err != nil {
		s.t.Fatal(err)
	}
}

func (s *session) finish() (remaining []string, err error) {
	s.t.Helper()
	if err := s.input.Close(); err != nil {
		s.t.Fatal(err)
	}
	for s.output.Scan() {
		remaining = append(remaining, s.output.Text())
	}
	return remaining, s.cmd.Wait()
}

func frameLabel(frame []byte) string {
	value, err := decode(frame)
	fields, ok := value.(map[string]any)
	if err != nil || !ok {
		return "malformed"
	}
	if method, ok := fields["method"].(string); ok {
		return method
	}
	return "response"
}

func TestExchangeCoversAttemptLifecycle(t *testing.T) {
	steps, err := Exchange(Version)
	if err != nil {
		t.Fatal(err)
	}
	var labels []string
	for _, step := range steps {
		labels = append(labels, step.From+" "+frameLabel(step.Frame))
	}
	want := []string{
		"client initialize", "server response", "client initialized",
		"client thread/start", "server response", "server thread/started",
		"client mcpServerStatus/list", "server response",
		"client turn/start", "server response", "server turn/started",
		"server item/started", "server item/completed", "server thread/tokenUsage/updated", "server turn/completed",
	}
	if !slices.Equal(labels, want) {
		t.Fatalf("exchange = %q, want %q", labels, want)
	}
}

func TestPeerReportsVersion(t *testing.T) {
	s := startPeer(t, Version, "--version")
	out, err := s.finish()
	if err != nil || !slices.Equal(out, []string{"codex-cli " + Version}) {
		t.Fatalf("version = %q, %v, %s", out, err, s.stderr.String())
	}
}

func TestPeerReplaysScriptedExchange(t *testing.T) {
	steps, err := Exchange(Version)
	if err != nil {
		t.Fatal(err)
	}
	s := startPeer(t, Version, "app-server")
	for i, step := range steps {
		if step.From == FromClient {
			s.send(step.Frame)
			continue
		}
		if !s.output.Scan() || !SameJSON(s.output.Bytes(), step.Frame) {
			t.Fatalf("step %d: got %q, want %s (%v)", i+1, s.output.Text(), step.Frame, s.output.Err())
		}
	}
	if out, err := s.finish(); err != nil || len(out) != 0 {
		t.Fatalf("after the exchange: %q, %v, %s", out, err, s.stderr.String())
	}
}

func TestPeerRejectsDeviation(t *testing.T) {
	steps, err := Exchange(Version)
	if err != nil {
		t.Fatal(err)
	}
	threadStart := slices.IndexFunc(steps, func(s Step) bool { return frameLabel(s.Frame) == "thread/start" })
	writable := bytes.Replace(steps[threadStart].Frame, []byte("read-only"), []byte("workspace-write"), 1)
	for name, tc := range map[string]struct {
		frames    [][]byte
		wantError string
	}{
		"writable sandbox": {[][]byte{writable}, "step 4: unexpected client frame"},
		"malformed frame":  {[][]byte{[]byte("{")}, "step 4: unexpected client frame"},
		"trailing brace":   {[][]byte{append(slices.Clip(steps[threadStart].Frame), '}')}, "step 4: unexpected client frame"},
		"trailing bracket": {[][]byte{append(slices.Clip(steps[threadStart].Frame), ' ', ']')}, "step 4: unexpected client frame"},
		"trailing value":   {[][]byte{append(slices.Clip(steps[threadStart].Frame), " {}"...)}, "step 4: unexpected client frame"},
		"early end":        {nil, "step 4: client input ended"},
	} {
		t.Run(name, func(t *testing.T) {
			s := startPeer(t, Version, "app-server")
			for i, step := range steps[:threadStart] {
				if step.From == FromClient {
					s.send(step.Frame)
				} else if !s.output.Scan() {
					t.Fatalf("step %d: no server frame", i+1)
				}
			}
			for _, frame := range tc.frames {
				s.send(frame)
			}
			out, err := s.finish()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(out) != 0 || !strings.Contains(s.stderr.String(), tc.wantError) {
				t.Fatalf("peer = %q, %v, %q; want exit 1 with %q", out, err, s.stderr.String(), tc.wantError)
			}
		})
	}
}

func TestPeerRejectsExtraFrame(t *testing.T) {
	steps, err := Exchange(Version)
	if err != nil {
		t.Fatal(err)
	}
	var client, server bytes.Buffer
	for _, step := range steps {
		if step.From == FromClient {
			client.Write(append(slices.Clip(step.Frame), '\n'))
		}
	}
	client.WriteString(`{"id":5,"method":"turn/start","params":{}}` + "\n")
	if err := Serve(Version, []string{"app-server"}, &client, &server); err == nil || !strings.Contains(err.Error(), "after the exchange") {
		t.Fatalf("extra frame: %v", err)
	}
}

func TestOverridesPrecedeTheAppServerCommand(t *testing.T) {
	overrides, ok := Overrides([]string{"-c", "notify=[]", "-c", `web_search="disabled"`, "app-server"})
	if !ok || !slices.Equal(overrides, []string{"notify=[]", `web_search="disabled"`}) {
		t.Errorf("Overrides = %q, %v", overrides, ok)
	}
	if overrides, ok := Overrides([]string{"app-server"}); !ok || overrides != nil {
		t.Errorf("Overrides without configuration = %q, %v", overrides, ok)
	}
}

func TestPeerRejectsUnsupportedInvocation(t *testing.T) {
	for name, tc := range map[string]struct {
		version string
		args    []string
		want    string
	}{
		"unknown version":  {"0.0.0", []string{"app-server"}, `no Codex fixture for CLI "0.0.0"`},
		"headless command": {Version, []string{"exec", "--json"}, "unsupported arguments"},
		"extra argument":   {Version, []string{"app-server", "--listen"}, "unsupported arguments"},
		"trailing config":  {Version, []string{"app-server", "-c", "notify=[]"}, "unsupported arguments"},
		"dangling config":  {Version, []string{"-c", "app-server"}, "unsupported arguments"},
		"empty config":     {Version, []string{"-c", "", "app-server"}, "unsupported arguments"},
		"other flag":       {Version, []string{"--profile", "evil", "app-server"}, "unsupported arguments"},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			err := Serve(tc.version, tc.args, strings.NewReader(""), &out)
			if err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
				t.Fatalf("Serve = %v, %q; want %q", err, out.String(), tc.want)
			}
		})
	}
}
