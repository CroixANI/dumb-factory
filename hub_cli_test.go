package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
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
	t.Parallel()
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
		args := args
		t.Run(name, func(t *testing.T) {
			t.Parallel()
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

func TestHubCLIRejectsInvalidSchedule(t *testing.T) {
	t.Parallel()
	zones := t.TempDir()
	hostZone := "TZif" + strings.Repeat("\x00", 35) + "\x01\x00\x00\x00\x04" + strings.Repeat("\x00", 6) + "XST\x00"
	if _, err := time.LoadLocationFromTZData("host", []byte(hostZone)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"posix/Europe/Warsaw", "right/Europe/Warsaw", "posixrules", "europe/warsaw"} {
		writeFixture(t, zones, name, hostZone)
	}
	for name, tc := range map[string]struct {
		flag, value string
	}{
		"empty zone":     {"time-zone", ""},
		"local zone":     {"time-zone", "Local"},
		"unknown zone":   {"time-zone", "Europe/Nowhere"},
		"empty part":     {"time-zone", "Europe//Warsaw"},
		"dot part":       {"time-zone", "./UTC"},
		"host posix":     {"time-zone", "posix/Europe/Warsaw"},
		"host leap":      {"time-zone", "right/Europe/Warsaw"},
		"host default":   {"time-zone", "posixrules"},
		"host case":      {"time-zone", "europe/warsaw"},
		"no hours":       {"quiet-hours", ""},
		"malformed":      {"quiet-hours", "midnight"},
		"outside a day":  {"quiet-hours", "00:00-24:00"},
		"equal ends":     {"quiet-hours", "10:00-10:00"},
		"single digit":   {"quiet-hours", "8:00-10:00"},
		"minute too big": {"quiet-hours", "08:60-10:00"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			cmd := hubCLICommand(t, dir, "hub", "--ui=127.0.0.1:0", "--"+tc.flag, tc.value)
			cmd.Env = append(cmd.Env, "ZONEINFO="+zones)
			out, _ := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitUsage {
				t.Fatalf("exit = %v, output = %s", cmd.ProcessState, out)
			}
			if !strings.Contains(string(out), fmt.Sprintf("invalid value %q for flag -%s", tc.value, tc.flag)) || !strings.Contains(string(out), "Usage: dumb-factory hub --ui") || strings.Contains(string(out), "hub listening") {
				t.Errorf("output = %s", out)
			}
			if entries := dirNames(t, dir); len(entries) != 0 {
				t.Errorf("the command wrote %v", entries)
			}
		})
	}
}

func TestHubCLINamesTheRightPlaceOfItsFlags(t *testing.T) {
	t.Parallel()
	const usage = "hub --ui <host:port> [--time-zone <IANA name>] [--quiet-hours <HH:MM-HH:MM>]"
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"address before": {[]string{"--ui=127.0.0.1:0", "hub", "--time-zone=UTC"}, "hub cannot follow --ui; it accepts only --ui, --time-zone and --quiet-hours after the command"},
		"zone before":    {[]string{"--time-zone=UTC", "hub", "--ui=127.0.0.1:0"}, "flag provided but not defined: -time-zone"},
		"hours before":   {[]string{"--quiet-hours=00:00-10:00", "hub", "--ui=127.0.0.1:0"}, "flag provided but not defined: -quiet-hours"},
		"factory zone":   {[]string{"--once", "--time-zone=UTC"}, "flag provided but not defined: -time-zone"},
	} {
		cmd := hubCLICommand(t, t.TempDir(), tc.args...)
		out, _ := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitUsage || !strings.Contains(string(out), tc.want) || !strings.Contains(string(out), usage) {
			t.Errorf("%s: %v, output = %s", name, cmd.ProcessState, out)
		}
	}
}

func TestHubEmbedsTheTimeZones(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "hub_cli.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, imported := range file.Imports {
		if imported.Path.Value == `"time/tzdata"` {
			return
		}
	}
	t.Error("a named time zone depends on the files of the system")
}

func TestHubCLIServesStatistics(t *testing.T) {
	testnet.RequireLoopback(t)
	dir := t.TempDir()
	root := hubStateRoot(dir)
	writeHubState(t, root, "first")
	at := time.Now().UTC()
	for name, value := range map[string]any{
		store.DailyFileName: store.DailyFile{SchemaVersion: store.DailySchemaVersion, WrittenAt: at, TasksWritten: true, LimitUseStartedAt: at, Days: []store.DailyRecord{}},
		store.TasksFileName: store.TasksFile{SchemaVersion: store.TasksSchemaVersion, Tasks: []store.TaskRecord{{
			CycleID: "cycle", IssueNumber: 7, Title: "A delivered task", Status: store.TaskSucceeded, Reason: store.DeliveryMerged, StartedAt: at.Add(-time.Hour), EndedAt: at, Listed: true,
		}}},
	} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		writeFixture(t, root, filepath.Join(store.AppDirName, "o", "first", name), string(data))
	}
	cmd, base := startHubCLIAt(t, dir, "127.0.0.1:0", "--time-zone", "Asia/Kathmandu", "--quiet-hours", "22:00-06:00")
	var page string
	waitFor(t, "the statistics", func() bool {
		var code int
		code, page = get(t, base+hub.StatisticsPath+"?days=30&repository=o/first")
		return code == http.StatusOK
	})
	for _, want := range []string{"quiet hours 22:00–06:00 · Asia/Kathmandu, UTC&#43;05:45", "#7 A delivered task", `href="r/o/first/#task=cycle"`, "Repositories · 1 of 1 contributes"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	waitFor(t, "the overview", func() bool { return hubRepositories(t, base) == "ready, o/first active" })
	if runtime.GOOS == "windows" {
		return
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("exit after SIGTERM = %v", err)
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

func startHubCLIAt(t *testing.T, dir, addr string, args ...string) (*exec.Cmd, string) {
	t.Helper()
	cmd := hubCLICommand(t, dir, append([]string{"hub", "--ui", addr}, args...)...)
	cmd.Env = append(cmd.Env, helperHubPollEnv+"=50ms")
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
