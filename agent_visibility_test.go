package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/dashboard"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testnet"
)

var (
	agentRowPattern = regexp.MustCompile(`<p class="agent-role"><strong>(\w+)</strong> (.*)</p>`)
	markupPattern   = regexp.MustCompile(`<[^>]*>`)
	liveAddrPattern = regexp.MustCompile(`msg="live dashboard listening" addr=(\S+)`)
)

func dashboardAgentRows(page string) string {
	var rows []string
	for _, match := range agentRowPattern.FindAllStringSubmatch(page, -1) {
		rows = append(rows, match[1]+" "+markupPattern.ReplaceAllString(match[2], ""))
	}
	return strings.Join(rows, "\n")
}

func listedAgentRows(t *testing.T, list string) string {
	t.Helper()
	var rows []string
	for _, line := range strings.Split(strings.TrimSpace(list), "\n")[1:] {
		role, settings, _ := strings.Cut(strings.TrimSpace(line), " ")
		fields := strings.Split(strings.TrimSpace(settings), " · ")
		if len(fields) != 5 {
			rows = append(rows, role+" "+fields[0])
			continue
		}
		row := fmt.Sprintf("%s %s · model %s · effort %s", role, fields[0], fields[1], fields[2])
		if strings.HasSuffix(line, " (temporary)") {
			row += " (temporary)"
		}
		rows = append(rows, row)
	}
	return strings.Join(rows, "\n")
}

type visibleFactory struct {
	*teleEnv
	control *agentControl
	mailbox *store.ControlMailbox
	lock    *store.RepoLock
	addr    string
}

func startVisibleFactory(t *testing.T, root string, cfg *config.Config) *visibleFactory {
	t.Helper()
	logs := &syncBuffer{}
	env := &teleEnv{t: t, root: root, logs: logs, logger: textLogger(logs), ticker: newManualTicker()}
	f := &visibleFactory{teleEnv: env, lock: ownRepo(t, root)}
	t.Cleanup(func() { _ = f.lock.Release() })
	env.tele = startTelemetry(env.logger, stateRootFunc(root), "o", "r", testFolder, 1, true, cfg, nil, "127.0.0.1:0", time.Now, func(time.Duration) store.Ticker { return env.ticker })
	if env.tele == nil {
		t.Fatalf("telemetry did not start:\n%s", logText(logs))
	}
	t.Cleanup(func() { env.tele.close(5 * time.Second) })
	f.addr = env.tele.dash.server.Addr().String()
	f.control = &agentControl{startup: cfg, live: config.NewLiveAgents(cfg), logger: discardLogger()}
	env.tele.follow(f.control.live)
	mailbox, err := f.lock.StartControlMailbox(controlAgents(f.control.live.Snapshot()))
	if err != nil {
		t.Fatal(err)
	}
	f.mailbox = mailbox
	return f
}

func (f *visibleFactory) stop() {
	f.t.Helper()
	f.tele.close(5 * time.Second)
	if err := errors.Join(f.mailbox.Close(), f.lock.Release()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *visibleFactory) send(want store.ControlOutcome, command store.ControlCommand) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ticket, err := store.SubmitControl(ctx, f.root, "o", "r", command)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.mailbox.Poll(ctx, f.control.handle); err != nil {
		f.t.Fatal(err)
	}
	if result, err := ticket.Wait(ctx); err != nil || result.Outcome != want {
		f.t.Fatalf("%s %s = %+v, %v; want %s", command.Name, command.Role, result, err, want)
	}
}

func (f *visibleFactory) wantRows(coder, reviewer string) {
	f.t.Helper()
	want := "Coder " + coder + "\nReviewer " + reviewer
	var list bytes.Buffer
	if err := printAgents(&list, f.root, "o/r"); err != nil {
		f.t.Fatal(err)
	}
	if got := listedAgentRows(f.t, list.String()); got != want {
		f.t.Fatalf("agents =\n%s\nwant\n%s", got, want)
	}
	agents := controlAgents(f.control.live.Snapshot())
	waitFor(f.t, "the dashboard to show\n"+want, func() bool {
		_, live := get(f.t, "http://"+f.addr+"/")
		offline, err := os.ReadFile(dashboard.Path(f.store().Dir()))
		status := liveStatus(f.t, f.addr).Agents
		return err == nil && status != nil && *status == agents && dashboardAgentRows(live) == want && dashboardAgentRows(string(offline)) == want
	})
}

func visibleConfig(reviewer bool) *config.Config {
	cfg := &config.Config{Repo: "o/r", Coder: config.AgentConfig{Provider: "claude", Model: "opus"}}
	if reviewer {
		cfg.Reviewer = &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "antigravity", Transport: "acp", Model: "gemini", Effort: "high"}}
	}
	return cfg
}

func switchCommand(role string, change store.ControlChange) store.ControlCommand {
	return store.ControlCommand{Name: store.ControlSwitch, Role: role, Change: &change}
}

func TestFirstLiveResponseShowsStartupAgents(t *testing.T) {
	testnet.RequireLoopback(t)
	for name, tc := range map[string]struct {
		reviewer bool
		row      string
	}{
		"enabled reviewer":  {true, "antigravity · model gemini · effort high"},
		"disabled reviewer": {false, "Disabled"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			lock := ownRepo(t, root)
			t.Cleanup(func() { _ = lock.Release() })
			cfg := visibleConfig(tc.reviewer)
			logs := &syncBuffer{}
			var status dashboard.Status
			var page string
			beforeFirstSnapshot := func(time.Duration) store.Ticker {
				match := liveAddrPattern.FindStringSubmatch(logText(logs))
				if match == nil {
					t.Fatalf("the live dashboard did not start:\n%s", logText(logs))
				}
				status = liveStatus(t, match[1])
				_, page = get(t, "http://"+match[1]+"/")
				return newManualTicker()
			}
			tele := startTelemetry(textLogger(logs), stateRootFunc(root), "o", "r", testFolder, 1, true, cfg, nil, "127.0.0.1:0", time.Now, beforeFirstSnapshot)
			if tele == nil {
				t.Fatalf("telemetry did not start:\n%s", logText(logs))
			}
			t.Cleanup(func() { tele.close(5 * time.Second) })
			if status.Version != 1 || status.GeneratedAt != nil {
				t.Fatalf("status version %d generated at %v, want the response before the first snapshot", status.Version, status.GeneratedAt)
			}
			if want := controlAgents(config.NewLiveAgents(cfg).Snapshot()); status.Agents == nil || *status.Agents != want {
				t.Errorf("first status agents = %+v, want %+v", status.Agents, want)
			}
			if got, want := dashboardAgentRows(page), "Coder claude · model opus · effort CLI default\nReviewer "+tc.row; got != want {
				t.Errorf("first page agents =\n%s\nwant\n%s", got, want)
			}
		})
	}
}

func TestEffectiveAgentsAgreeInEveryView(t *testing.T) {
	testnet.RequireLoopback(t)
	const fileCoder, fileReviewer = "claude · model opus · effort CLI default", "antigravity · model gemini · effort high"
	const otherCoder, otherReviewer = "codex · model gpt · effort CLI default (temporary)", "claude · model sonnet · effort CLI default (temporary)"
	resetCoder := store.ControlCommand{Name: store.ControlReset, Role: "coder"}
	resetReviewer := store.ControlCommand{Name: store.ControlReset, Role: "reviewer"}
	reload := store.ControlCommand{Name: store.ControlReload}
	useCodex := switchCommand("coder", store.ControlChange{Provider: controlValue("codex"), Model: controlValue("gpt")})
	useClaude := switchCommand("reviewer", store.ControlChange{Provider: controlValue("claude"), Model: controlValue("sonnet")})

	root := t.TempDir()
	f := startVisibleFactory(t, root, visibleConfig(true))
	var file *config.Config
	var fileErr error
	f.control.load = func(context.Context) (*config.Config, error) { return file, fileErr }
	f.wantRows(fileCoder, fileReviewer)

	f.send(store.ControlApplied, useCodex)
	f.wantRows(otherCoder, fileReviewer)
	f.send(store.ControlUnchanged, useCodex)
	f.wantRows(otherCoder, fileReviewer)
	f.send(store.ControlApplied, useClaude)
	f.wantRows(otherCoder, otherReviewer)
	f.send(store.ControlApplied, resetCoder)
	f.wantRows(fileCoder, otherReviewer)
	f.send(store.ControlApplied, useCodex)
	f.send(store.ControlApplied, resetReviewer)
	f.wantRows(otherCoder, fileReviewer)
	f.send(store.ControlApplied, switchCommand("coder", store.ControlChange{Provider: controlValue("claude"), Model: controlValue("opus")}))
	f.wantRows(fileCoder, fileReviewer)
	f.send(store.ControlUnchanged, resetCoder)
	f.send(store.ControlApplied, switchCommand("reviewer", store.ControlChange{Transport: controlValue("headless")}))
	f.wantRows(fileCoder, fileReviewer+" (temporary)")

	f.send(store.ControlApplied, useCodex)
	fileErr = errors.New("parse failed")
	f.send(store.ControlRefused, reload)
	file, fileErr = visibleConfig(true), nil
	file.Coder.Model, file.Reviewer.Transport, file.Reviewer.Provider = "haiku", "acp", "codex"
	f.send(store.ControlRefused, reload)
	f.wantRows(otherCoder, fileReviewer+" (temporary)")
	file.Reviewer.Provider = "antigravity"
	f.send(store.ControlApplied, reload)
	f.wantRows("claude · model haiku · effort CLI default", fileReviewer)

	f.send(store.ControlApplied, useCodex)
	f.send(store.ControlApplied, useClaude)
	f.wantRows(otherCoder, otherReviewer)
	f.stop()
	f = startVisibleFactory(t, root, visibleConfig(true))
	f.wantRows(fileCoder, fileReviewer)
}

func TestDisabledReviewerStaysDisabledInEveryView(t *testing.T) {
	testnet.RequireLoopback(t)
	f := startVisibleFactory(t, t.TempDir(), visibleConfig(false))
	f.wantRows("claude · model opus · effort CLI default", "Disabled")
	f.send(store.ControlRefused, switchCommand("reviewer", store.ControlChange{Model: controlValue("sonnet")}))
	f.send(store.ControlApplied, switchCommand("coder", store.ControlChange{Effort: controlValue("high")}))
	f.wantRows("claude · model opus · effort high (temporary)", "Disabled")
}

func TestSwitchKeepsTheAgentOfRecordedAttempts(t *testing.T) {
	testnet.RequireLoopback(t)
	f := startVisibleFactory(t, t.TempDir(), visibleConfig(true))
	started := time.Now().UTC().Add(-time.Minute)
	ended := started.Add(time.Second)
	attempt := store.Step{
		BlueprintID: store.BlueprintIssue, StageID: "implementation", WorkerID: "coder", Attempt: 1, Role: "coding",
		Provider: "claude", Model: "opus", Settings: &store.AgentSettings{Model: "opus", Effort: "low"}, StartedAt: &started,
	}
	completed := attempt
	completed.FinishedAt, completed.Status = &ended, store.StepStatusSuccess
	done := f.beginIssueRun(1, 7)
	done.Steps = []store.Step{completed}
	f.finishRun(done, store.StatusSucceeded, store.StageCompleted)
	running := f.beginIssueRun(1, 8)
	running.Stage, running.ActiveStep = store.StageCoding, &attempt
	if !f.tele.w.Update(running, nil) {
		t.Fatal("telemetry dropped the running attempt")
	}

	f.send(store.ControlApplied, switchCommand("coder", store.ControlChange{Provider: controlValue("codex"), Model: controlValue("gpt")}))
	f.wantRows("codex · model gpt · effort CLI default (temporary)", "antigravity · model gemini · effort high")
	wantAttempt := func(step *store.Step) {
		t.Helper()
		if step == nil || step.Provider != "claude" || step.Model != "opus" || step.Settings == nil || *step.Settings != *attempt.Settings {
			t.Fatalf("attempt after the switch = %+v, want the agent that ran it", step)
		}
	}
	var status dashboard.Status
	waitFor(t, "both runs", func() bool {
		status = liveStatus(t, f.addr)
		return len(status.Recent) == 1 && len(status.Active) == 1 && status.Active[0].ActiveStep != nil
	})
	wantAttempt(&status.Recent[0].Steps[0])
	wantAttempt(status.Active[0].ActiveStep)

	running.ActiveStep, running.Steps = nil, []store.Step{completed}
	f.finishRun(running, store.StatusSucceeded, store.StageCompleted)
	waitFor(t, "the finished attempt", func() bool { status = liveStatus(t, f.addr); return len(status.Recent) == 2 })
	_, live := get(t, "http://"+f.addr+"/")
	offline, err := os.ReadFile(dashboard.Path(f.store().Dir()))
	if err != nil {
		t.Fatal(err)
	}
	const details = `<td>claude<div class="cov">opus</div><div class="cov">requested model opus, effort low</div></td>`
	for name, page := range map[string]string{"live": live, "offline": string(offline)} {
		if n := strings.Count(page, details); n != 2 {
			t.Errorf("%s page names the former agent on %d attempts, want 2", name, n)
		}
	}
	for _, issue := range []int{7, 8} {
		run := runForIssue(t, f.runs(), issue)
		wantAttempt(&run.Steps[0])
	}
}
