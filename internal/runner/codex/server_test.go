package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/testcmd"
	"dumb-factory/internal/testcmd/codexpeer"
)

const (
	recordMode = "codex-record"
	answerMode = "codex-answer"
	floodMode  = "codex-flood"
	stallMode  = "codex-stall"
	deafMode   = "codex-deaf"
	exitMode   = "codex-exit"
	hangUpMode = "codex-hang-up"
	threadMode = "codex-thread"

	initializationSteps = 3
	unexpectedExitCode  = 5

	codexHomeVar  = "CODEX_HOME"
	launchFile    = "launch.json"
	framesFile    = "frames.jsonl"
	stderrMarker  = "CODEX-STDERR-SENTINEL\n"
	agentMarker   = "AGENT-SENTINEL"
	fixtureAgent  = "codex_cli_rs/0.177.3 (Fixture OS; x86_64) fixture-terminal (dumb-factory; 0)"
	floodPrefix   = 4 << 20
	blockedFrame  = 900 << 10
	cleanupBudget = 10 * time.Second
)

type launchRecord struct {
	Args      []string
	Dir       string
	CodexHome string
	Loaded    []string
}

func TestMain(m *testing.M) {
	testcmd.Dispatch(runPeer)
	os.Exit(m.Run())
}

func runPeer(c testcmd.Command) int {
	switch c.Mode {
	case codexpeer.Mode:
		return codexpeer.Run(c)
	case recordMode:
		return recordLaunch(c)
	case threadMode:
		return serveThread(c)
	case childMode:
		return serveSubmissionChild(c)
	case floodMode:
		flood := []byte(strings.Repeat(stderrMarker, floodPrefix/len(stderrMarker)))
		testcmd.Must(writeAll(os.Stderr, flood))
		go func() {
			for {
				if writeAll(os.Stderr, flood) != nil {
					return
				}
			}
		}()
		return serveInitialization(c, os.Stdin)
	case exitMode:
		if serveInitialization(c, os.Stdin) != 0 {
			return 1
		}
		testcmd.Must(writeAll(os.Stderr, []byte(stderrMarker)))
		return unexpectedExitCode
	case hangUpMode:
		if _, err := bufio.NewReader(os.Stdin).ReadBytes('\n'); err != nil {
			return 3
		}
		return unexpectedExitCode
	case answerMode:
		c.StartHeartbeat(c.Data[1])
		answerInitialize(c.Data[0])
		_, _ = io.Copy(io.Discard, os.Stdin)
		return 0
	case stallMode:
		c.StartHeartbeat(c.Data[0])
		time.Sleep(time.Minute)
		return 0
	case deafMode:
		answerInitialize(fixtureAgent)
		c.StartHeartbeat(c.Data[0])
		time.Sleep(time.Minute)
		return 0
	}
	return 2
}

func writeAll(w io.Writer, data []byte) error {
	_, err := w.Write(data)
	return err
}

func recordLaunch(c testcmd.Command) int {
	dir, err := os.Getwd()
	testcmd.Must(err)
	home := os.Getenv(codexHomeVar)
	record, err := json.Marshal(launchRecord{Args: c.Args, Dir: dir, CodexHome: home, Loaded: loadedServers(home, dir)})
	testcmd.Must(err)
	testcmd.Write(c.File(launchFile), string(record))
	frames, err := os.Create(c.File(framesFile))
	testcmd.Must(err)
	defer func() { testcmd.Must(frames.Close()) }()
	return serveInitialization(c, io.TeeReader(os.Stdin, frames))
}

func loadedServers(home, dir string) []string {
	var sources []string
	if home != "" {
		sources = append(sources, filepath.Join(home, configFile))
	}
	for ; ; dir = filepath.Dir(dir) {
		sources = append(sources, filepath.Join(dir, configDir, configFile))
		if filepath.Dir(dir) == dir {
			break
		}
	}
	var names []string
	for _, source := range sources {
		data, err := os.ReadFile(source)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if table, ok := strings.CutPrefix(strings.TrimSpace(line), "["+serversConfig+"."); ok {
				name, _, _ := strings.Cut(strings.TrimSuffix(table, "]"), ".")
				names = append(names, name)
			}
		}
	}
	return names
}

func serveInitialization(c testcmd.Command, in io.Reader) int {
	if err := replayInitialization(c.Args, in); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func replayInitialization(args []string, in io.Reader) error {
	if _, ok := codexpeer.Overrides(args); !ok {
		return fmt.Errorf("unsupported arguments %q", args)
	}
	steps, err := codexpeer.Exchange(codexpeer.Version)
	if err != nil {
		return err
	}
	frames := bufio.NewScanner(in)
	if err := replaySteps(frames, steps[:initializationSteps]); err != nil {
		return err
	}
	if frames.Scan() {
		return errors.New("unexpected client frame after initialization")
	}
	return frames.Err()
}

func replaySteps(frames *bufio.Scanner, steps []codexpeer.Step) error {
	for i, step := range steps {
		if step.From == codexpeer.FromServer {
			if err := writeAll(os.Stdout, append(slices.Clip(step.Frame), '\n')); err != nil {
				return err
			}
			continue
		}
		if !frames.Scan() || !codexpeer.SameJSON(frames.Bytes(), step.Frame) {
			return fmt.Errorf("step %d: missing or unexpected client frame: %w", i+1, frames.Err())
		}
	}
	return nil
}

func answerInitialize(userAgent string) {
	if _, err := bufio.NewReader(os.Stdin).ReadBytes('\n'); err != nil {
		os.Exit(3)
	}
	frame, err := json.Marshal(map[string]any{"id": 1, "result": map[string]any{
		"codexHome": "/fixture/codex-home", "platformFamily": "unix", "platformOs": "linux", "userAgent": userAgent,
	}})
	testcmd.Must(err)
	testcmd.Must(writeAll(os.Stdout, append(frame, '\n')))
}

func workDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "work tree")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func install(t *testing.T, mode string, data ...string) string {
	t.Helper()
	return testcmd.Install(t, filepath.Join(t.TempDir(), "codex"), mode, data...)
}

func startServer(ctx context.Context, t *testing.T, l Launch) *server {
	t.Helper()
	s, err := start(ctx, l)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	return s
}

func TestStartLaunchesAppServerInWorkingDirectory(t *testing.T) {
	exe := install(t, recordMode)
	dir := workDir(t)
	s := startServer(context.Background(), t, Launch{Executable: exe, Dir: dir})
	if s.version != codexpeer.Version {
		t.Errorf("version = %q, want %q", s.version, codexpeer.Version)
	}
	if err := s.close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	var record launchRecord
	if err := json.Unmarshal([]byte(testcmd.Read(filepath.Join(filepath.Dir(exe), launchFile))), &record); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(record.Args, []string{"app-server"}) {
		t.Errorf("arguments = %q, want [app-server]", record.Args)
	}
	want, errWant := os.Stat(dir)
	got, errGot := os.Stat(record.Dir)
	if errWant != nil || errGot != nil || !os.SameFile(want, got) {
		t.Errorf("working directory = %q, want %q: %v %v", record.Dir, dir, errWant, errGot)
	}
	steps, err := codexpeer.Exchange(codexpeer.Version)
	if err != nil {
		t.Fatal(err)
	}
	sent := bytes.Split(bytes.TrimSpace([]byte(testcmd.Read(filepath.Join(filepath.Dir(exe), framesFile)))), []byte("\n"))
	if len(sent) != 2 || !codexpeer.SameJSON(sent[0], steps[0].Frame) || !codexpeer.SameJSON(sent[1], steps[2].Frame) {
		t.Errorf("client frames = %q, want initialize and initialized from the fixture", sent)
	}
}

func TestStartRejectsInvalidLaunchBeforeStarting(t *testing.T) {
	exe := install(t, recordMode)
	dir := workDir(t)
	file := filepath.Join(dir, "file")
	testcmd.Write(file, "")
	planted := filepath.Join(dir, "bin")
	if err := os.Mkdir(planted, 0o700); err != nil {
		t.Fatal(err)
	}
	plantedName := filepath.Base(testcmd.Install(t, filepath.Join(planted, "codex"), recordMode))
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, tc := range map[string]struct {
		ctx  context.Context
		l    Launch
		want error
	}{
		"canceled":           {canceled, Launch{Executable: exe, Dir: dir}, context.Canceled},
		"missing executable": {context.Background(), Launch{Dir: dir}, errInvalidLaunch},
		"relative directory": {context.Background(), Launch{Executable: exe, Dir: "work tree"}, errInvalidLaunch},
		"missing directory":  {context.Background(), Launch{Executable: exe, Dir: filepath.Join(dir, "missing")}, errInvalidLaunch},
		"file as directory":  {context.Background(), Launch{Executable: exe, Dir: file}, errInvalidLaunch},
		"absent program":     {context.Background(), Launch{Executable: filepath.Join(dir, "absent.exe"), Dir: dir}, fs.ErrNotExist},
		"unknown program":    {context.Background(), Launch{Executable: "dumb-factory-missing-codex", Dir: dir}, exec.ErrNotFound},
		"dot relative path":  {context.Background(), Launch{Executable: "./bin/" + plantedName, Dir: dir}, errInvalidLaunch},
		"relative path":      {context.Background(), Launch{Executable: filepath.Join("bin", plantedName), Dir: dir}, errInvalidLaunch},
		"backslash path":     {context.Background(), Launch{Executable: `bin\` + plantedName, Dir: dir}, errInvalidLaunch},
	} {
		t.Run(name, func(t *testing.T) {
			if s, err := start(tc.ctx, tc.l); s != nil || !errors.Is(err, tc.want) {
				t.Errorf("start = %v, %v; want %v", s, err, tc.want)
			}
		})
	}
	if testcmd.Exists(filepath.Join(filepath.Dir(exe), launchFile)) {
		t.Error("an invalid launch started the executable")
	}
	if testcmd.Exists(filepath.Join(planted, launchFile)) {
		t.Error("a relative path started an executable from the working directory")
	}
}

func TestCloseReportsAnUnsuccessfulExit(t *testing.T) {
	s := startServer(context.Background(), t, Launch{Executable: install(t, exitMode), Dir: workDir(t)})
	err := s.close()
	if !errors.Is(err, errServerExit) || errors.Is(err, errForcedStop) {
		t.Fatalf("close = %v, want an unsuccessful exit", err)
	}
	if want := fmt.Sprintf("code %d", unexpectedExitCode); !strings.Contains(err.Error(), want) {
		t.Errorf("close = %v, want %s", err, want)
	}
	if strings.Contains(err.Error(), strings.TrimSpace(stderrMarker)) {
		t.Errorf("close = %v, want no diagnostic output", err)
	}
	if again := s.close(); !errors.Is(again, errServerExit) {
		t.Errorf("second close = %v, want the same exit failure", again)
	}
}

func TestStartRequiresSupportedPeerVersion(t *testing.T) {
	for name, tc := range map[string]struct {
		agent string
		ok    bool
	}{
		"supported":           {fixtureAgent, true},
		"bare supported":      {"codex_cli_rs/0.177.3", true},
		"older release":       {"codex_cli_rs/0.150.0 (Linux) " + agentMarker, false},
		"prerelease":          {"codex_cli_rs/0.177.3-alpha.1 (Linux)", false},
		"missing originator":  {"0.177.3 " + agentMarker, false},
		"empty agent":         {"", false},
		"unparseable version": {agentMarker + "/1.2 (Linux)", false},
	} {
		t.Run(name, func(t *testing.T) {
			heartbeat := filepath.Join(t.TempDir(), "heartbeat")
			s, err := start(context.Background(), Launch{Executable: install(t, answerMode, tc.agent, heartbeat), Dir: workDir(t)})
			if tc.ok {
				if err != nil || s.version != codexpeer.Version {
					t.Fatalf("start = %v, %v", s, err)
				}
				if err := s.close(); err != nil {
					t.Errorf("close: %v", err)
				}
			} else if s != nil || !errors.Is(err, errUnsupportedPeer) || strings.Contains(err.Error(), agentMarker) {
				t.Errorf("start = %v, %v; want an unsupported peer without its agent text", s, err)
			}
			testcmd.AssertHeartbeatStopped(t, heartbeat)
		})
	}
}

func TestStartReportsAPeerThatExitsEarly(t *testing.T) {
	s, err := start(context.Background(), Launch{Executable: install(t, hangUpMode), Dir: workDir(t)})
	if s != nil || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("start = %v, %v; want an unexpected EOF", s, err)
	}
}

func TestStartIgnoresStandardErrorFlood(t *testing.T) {
	diagnostics, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stderr
	os.Stderr = diagnostics
	defer func() { os.Stderr = original }()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s := startServer(ctx, t, Launch{Executable: install(t, floodMode), Dir: workDir(t)})
	if err := s.close(); err != nil {
		t.Errorf("close: %v", err)
	}
	os.Stderr = original
	if err := diagnostics.Close(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(testcmd.Read(diagnostics.Name()), strings.TrimSpace(stderrMarker)) {
		t.Error("the factory copied the server's standard error")
	}
}

func TestStartCancellationStopsAStalledPeer(t *testing.T) {
	for name, deadline := range map[string]bool{"cancel": false, "deadline": true} {
		t.Run(name, func(t *testing.T) {
			heartbeat := filepath.Join(t.TempDir(), "heartbeat")
			l := Launch{Executable: install(t, stallMode, heartbeat), Dir: workDir(t)}
			timeout, want := time.Minute, context.Canceled
			if deadline {
				timeout, want = time.Second, context.DeadlineExceeded
			}
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				s, err := start(ctx, l)
				if s != nil {
					err = errors.New("a stalled peer initialized")
				}
				result <- err
			}()
			testcmd.AwaitHeartbeat(t, heartbeat)
			if !deadline {
				cancel()
			}
			<-ctx.Done()
			begin := time.Now()
			select {
			case err := <-result:
				if !errors.Is(err, want) {
					t.Errorf("start = %v, want %v", err, want)
				}
			case <-time.After(cleanupBudget):
				t.Fatal("startup did not stop after cancellation")
			}
			if elapsed := time.Since(begin); elapsed > shutdownGrace+cleanupBudget/2 {
				t.Errorf("cleanup took %s", elapsed)
			}
			testcmd.AssertHeartbeatStopped(t, heartbeat)
		})
	}
}

func TestCancellationBoundsABlockedWrite(t *testing.T) {
	heartbeat := filepath.Join(t.TempDir(), "heartbeat")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := startServer(ctx, t, Launch{Executable: install(t, deafMode, heartbeat), Dir: workDir(t)})
	testcmd.AwaitHeartbeat(t, heartbeat)
	written := make(chan error, 1)
	go func() {
		written <- s.conn.notify("fixture/pad", map[string]string{"pad": strings.Repeat("a", blockedFrame)})
	}()
	select {
	case err := <-written:
		t.Fatalf("a peer that stopped reading accepted the frame: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-written:
		if err == nil {
			t.Error("the blocked write succeeded after cancellation")
		}
	case <-time.After(cleanupBudget):
		t.Fatal("the blocked write outlived cancellation")
	}
	closed := make(chan error, 1)
	go func() { closed <- s.close() }()
	select {
	case err := <-closed:
		if !errors.Is(err, errForcedStop) {
			t.Errorf("close = %v, want a forced stop", err)
		}
	case <-time.After(cleanupBudget):
		t.Fatal("close did not finish")
	}
	testcmd.AssertHeartbeatStopped(t, heartbeat)
}

func spawnServer(ctx context.Context, t *testing.T, l Launch) *server {
	t.Helper()
	s, err := spawn(ctx, l)
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	return s
}

func awaitResult(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(cleanupBudget):
		t.Fatal("the server outlived its cleanup budget")
	}
	return nil
}

func TestStartReportsAFailedProcessCleanup(t *testing.T) {
	for name, tc := range map[string]struct {
		mode   string
		data   []string
		cancel bool
		want   error
	}{
		"unsupported peer": {mode: answerMode, data: []string{agentMarker}, want: errUnsupportedPeer},
		"cancellation":     {mode: stallMode, cancel: true, want: context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			heartbeat := filepath.Join(t.TempDir(), "heartbeat")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := spawnServer(ctx, t, Launch{Executable: install(t, tc.mode, append(tc.data, heartbeat)...), Dir: workDir(t)})
			stop := s.stopTree
			s.stopTree = func(limit time.Duration) error {
				return errors.Join(stop(limit), hostcmd.ErrSurvivors)
			}
			result := make(chan error, 1)
			go func() { result <- s.handshake(ctx) }()
			if tc.cancel {
				testcmd.AwaitHeartbeat(t, heartbeat)
				cancel()
			}
			err := awaitResult(t, result)
			if !errors.Is(err, tc.want) || !errors.Is(err, ErrProcessCleanup) || !errors.Is(err, hostcmd.ErrSurvivors) {
				t.Errorf("start = %v; want %v with a process cleanup failure", err, tc.want)
			}
			testcmd.AssertHeartbeatStopped(t, heartbeat)
		})
	}
}

func TestCloseBoundsAServerThatSurvivesItsForcedStop(t *testing.T) {
	heartbeat := filepath.Join(t.TempDir(), "heartbeat")
	s := spawnServer(context.Background(), t, Launch{Executable: install(t, stallMode, heartbeat), Dir: workDir(t)})
	testcmd.AwaitHeartbeat(t, heartbeat)
	refused := errors.New("fixture refused the forced stop")
	s.killTree = func() error { return refused }
	result := make(chan error, 1)
	go func() { result <- s.close() }()
	err := awaitResult(t, result)
	for _, want := range []error{errForcedStop, ErrProcessCleanup, errServerAlive, refused} {
		if !errors.Is(err, want) {
			t.Errorf("close = %v, want %v", err, want)
		}
	}
	if errors.Is(err, hostcmd.ErrSurvivors) {
		t.Errorf("close = %v, want verified descendant termination", err)
	}
	if again := s.close(); !errors.Is(again, errServerAlive) {
		t.Errorf("second close = %v, want the same unverified stop", again)
	}
	testcmd.AssertHeartbeatStopped(t, heartbeat)
}
