package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/hub"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testnet"
)

func hubCLICommand(t *testing.T, dir string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(hubTestContext(t), os.Args[0], append([]string{"-test.run=^TestHelperProcessRun$", "--"}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{
		helperRunEnv + "=1",
		"GORACE=atexit_sleep_ms=0",
		"PATH=" + dir,
		"HOME=" + dir,
		"USERPROFILE=" + dir,
		"XDG_STATE_HOME=" + dir,
		"LocalAppData=" + dir,
		"XDG_CACHE_HOME=" + dir,
		"GOCOVERDIR=" + t.TempDir(),
	}
	return cmd
}

func hubStateRoot(home string) string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support")
	}
	return home
}

func hubTestContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func TestHubCLIInvalidArguments(t *testing.T) {
	for name, args := range map[string][]string{
		"no address":       {"hub"},
		"empty address":    {"hub", "--ui", ""},
		"missing value":    {"hub", "--ui"},
		"no port":          {"hub", "--ui", "127.0.0.1"},
		"port name":        {"hub", "--ui", "127.0.0.1:http"},
		"empty brackets":   {"hub", "--ui", "[]:0"},
		"malformed host":   {"hub", "--ui", "bad host:0"},
		"malformed IPv4":   {"hub", "--ui", "127.0.0.999:0"},
		"malformed IPv6":   {"hub", "--ui", "[:::]:0"},
		"port range":       {"hub", "--ui", "127.0.0.1:65536"},
		"positional":       {"hub", "127.0.0.1:0"},
		"trailing":         {"hub", "--ui=127.0.0.1:0", "extra"},
		"unknown flag":     {"hub", "--ui=127.0.0.1:0", "--slots=2"},
		"address before":   {"--ui=127.0.0.1:0", "hub"},
		"factory config":   {"--config=x.json", "hub", "--ui=127.0.0.1:0"},
		"factory one shot": {"--once", "hub", "--ui=127.0.0.1:0"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			cmd := hubCLICommand(t, dir, args...)
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitUsage {
				t.Fatalf("exit = %v, output = %s", err, out)
			}
			if !strings.Contains(string(out), "Usage") || strings.Contains(string(out), "hub listening") {
				t.Errorf("output = %s", out)
			}
			if entries := dirNames(t, dir); len(entries) != 0 {
				t.Errorf("the command wrote %v", entries)
			}
		})
	}
}

func TestHubCLIAddressInUse(t *testing.T) {
	testnet.RequireLoopback(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	cmd := hubCLICommand(t, t.TempDir(), "hub", "--ui", listener.Addr().String())
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitFailure {
		t.Fatalf("exit = %v, output = %s", err, out)
	}
	if !strings.Contains(string(out), "listen on "+listener.Addr().String()) {
		t.Errorf("output = %s", out)
	}
}

func startHubCLI(t *testing.T, dir string) (*exec.Cmd, string) {
	t.Helper()
	return startHubCLIAt(t, dir, "127.0.0.1:0")
}

func startHubCLIAt(t *testing.T, dir, addr string) (*exec.Cmd, string) {
	t.Helper()
	cmd := hubCLICommand(t, dir, "hub", "--ui", addr)
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	lines := bufio.NewReader(output)
	line, err := lines.ReadString('\n')
	if err != nil {
		t.Fatalf("read hub output: %q, %v", line, err)
	}
	match := regexp.MustCompile(`msg="hub listening" addr=(\S+)`).FindStringSubmatch(line)
	if match == nil {
		t.Fatalf("first line = %q", line)
	}
	go func() { _, _ = io.Copy(io.Discard, lines) }()
	return cmd, "http://" + match[1]
}

func hubRepositories(t *testing.T, base string) string {
	t.Helper()
	response, err := http.Get(base + hub.OverviewPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return ""
	}
	var overview struct {
		Repositories []struct {
			Repository string      `json:"repository"`
			State      fleet.State `json:"state"`
		} `json:"repositories"`
	}
	if err := json.NewDecoder(response.Body).Decode(&overview); err != nil {
		t.Fatal(err)
	}
	names := []string{"ready"}
	for _, repo := range overview.Repositories {
		names = append(names, repo.Repository+" "+string(repo.State))
	}
	return strings.Join(names, ", ")
}

func writeHubState(t *testing.T, root, name string) {
	t.Helper()
	data, err := json.Marshal(store.FactoryState{
		SchemaVersion: store.StateSchemaVersion, Repository: "o/" + name,
		Status: store.ProcessRunning, HeartbeatAt: time.Now(), Slots: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, root, filepath.Join(store.AppDirName, "o", name, store.StateFileName), string(data))
}

func TestHubCLIServesUntilItIsStopped(t *testing.T) {
	testnet.RequireLoopback(t)
	dir := t.TempDir()
	cmd, base := startHubCLI(t, dir)
	waitFor(t, "an empty overview", func() bool { return hubRepositories(t, base) == "ready" })
	if entries := dirNames(t, dir); len(entries) != 0 {
		t.Errorf("the hub wrote %v", entries)
	}

	root := hubStateRoot(dir)
	writeHubState(t, root, "first")
	waitFor(t, "the new repository", func() bool { return hubRepositories(t, base) == "ready, o/first active" })
	repository := filepath.Join(root, store.AppDirName, "o", "first")
	if entries := dirNames(t, repository); len(entries) != 1 || entries[0] != store.StateFileName {
		t.Errorf("the hub wrote into the repository state: %v", entries)
	}

	if runtime.GOOS == "windows" {
		return
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil || cmd.ProcessState.ExitCode() != exitOK {
		t.Errorf("exit after SIGTERM = %v", err)
	}
}

func TestHubCLIStopsOnInterrupt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses Unix signals")
	}
	testnet.RequireLoopback(t)
	cmd, _ := startHubCLI(t, t.TempDir())
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil || cmd.ProcessState.ExitCode() != exitOK {
		t.Errorf("exit after SIGINT = %v", err)
	}
}

type recordingOutput struct{ snapshots chan *fleet.Snapshot }

func (o recordingOutput) Publish(snap *fleet.Snapshot) { o.snapshots <- snap }

func TestEveryOutputReceivesEachSnapshot(t *testing.T) {
	root := t.TempDir()
	writeHubState(t, root, "first")
	outputs := []recordingOutput{{make(chan *fleet.Snapshot, 1)}, {make(chan *fleet.Snapshot, 1)}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		publishFleet(ctx, fleet.NewReader(root, fleet.Options{Interval: time.Hour}), outputs[0], outputs[1])
	}()
	first, second := <-outputs[0].snapshots, <-outputs[1].snapshots
	cancel()
	<-done
	if first != second || len(first.Repositories) != 1 {
		t.Errorf("outputs received %+v and %+v", first, second)
	}
}
