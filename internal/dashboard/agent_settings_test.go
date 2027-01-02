package dashboard

import (
	"strings"
	"testing"

	"dumb-factory/internal/store"
)

func TestTaskPageShowsRequestedAgentSettings(t *testing.T) {
	r := reviewedRun()
	r.Steps[0].Settings = &store.AgentSettings{Model: "haiku", Effort: "low"}
	r.Steps[1].Settings = &store.AgentSettings{}
	r.Steps[2].Settings = &store.AgentSettings{Effort: "medium"}
	for mode, page := range reviewedPages(t, r) {
		timeline := taskBlock(t, taskPage(t, page, "cycle-7"), "timeline")
		implementation := between(t, timeline, `data-execution="run-7/implementation/1"`, "</li>")
		requireAll(t, mode+" implementation", implementation, `<p class="task-facts">claude / opus · requested model haiku, effort low · <time`)
		review := between(t, timeline, `data-execution="run-7/review/1"`, "</li>")
		requireAll(t, mode+" review", review, `claude / opus · requested model CLI default, effort CLI default · <time`)
		fix := between(t, timeline, `data-execution="run-7/fix/1"`, "</li>")
		requireAll(t, mode+" fix", fix, `claude / opus · requested model CLI default, effort medium · <time`)
		failed := between(t, timeline, `data-execution="run-7/review/2"`, "</li>")
		if strings.Contains(failed, "requested model") {
			t.Errorf("%s: a step without recorded settings shows them: %s", mode, failed)
		}
	}
}

func TestRunDetailsShowRequestedAgentSettings(t *testing.T) {
	r := reviewedRun()
	r.Steps[0].Settings = &store.AgentSettings{Model: "haiku", Effort: "low"}
	r.Steps[1].Settings = &store.AgentSettings{}
	for mode, page := range reviewedPages(t, r) {
		rows := strings.Split(page, `<tr class="step"`)
		var implementation, review string
		for _, row := range rows[1:] {
			switch {
			case strings.Contains(row, `data-execution="run-7/implementation/1"`):
				implementation = row
			case strings.Contains(row, `data-execution="run-7/review/1"`):
				review = row
			}
		}
		requireAll(t, mode+" implementation row", implementation, `<td>claude<div class="cov">opus</div><div class="cov">requested model haiku, effort low</div></td>`)
		requireAll(t, mode+" review row", review, `<td>claude<div class="cov">opus</div><div class="cov">requested model CLI default, effort CLI default</div></td>`)
	}
}

func agentSnapshot(coder, reviewer store.ControlRole) *store.Snapshot {
	return &store.Snapshot{GeneratedAt: t0, Agents: &store.ControlAgents{Coder: coder, Reviewer: reviewer}}
}

func TestConfiguredAgentsWhenIdle(t *testing.T) {
	snap := agentSnapshot(store.ControlRole{Enabled: true, Provider: "codex"}, store.ControlRole{})
	active := dashboardSection(t, render(t, Input{Snapshot: snap}), "active")
	requireAll(t, "configured roles", active,
		`<strong>Coder</strong> <span>codex · <span class="muted">model</span> CLI default · <span class="muted">effort</span> CLI default</span>`,
		`<strong>Reviewer</strong> <span class="muted">Disabled</span>`)
	if strings.Contains(dashboardSection(t, render(t, Input{}), "active"), "agent-role") {
		t.Error("a snapshot without agents shows their row")
	}
}

func TestTemporaryMarkFollowsEachRole(t *testing.T) {
	const coderRow = `<strong>Coder</strong> <span>codex · <span class="muted">model</span> gpt · <span class="muted">effort</span> high`
	const reviewerRow = `<strong>Reviewer</strong> <span>claude · <span class="muted">model</span> opus · <span class="muted">effort</span> CLI default`
	mark := map[bool]string{false: "</span></p>", true: " (temporary)</span></p>"}
	server := NewServer(ServerOptions{Slots: 1})
	for _, tc := range []struct {
		name            string
		coder, reviewer bool
	}{{"neither", false, false}, {"coder", true, false}, {"both", true, true}, {"reviewer", false, true}, {"neither again", false, false}} {
		t.Run(tc.name, func(t *testing.T) {
			snap := agentSnapshot(
				store.ControlRole{Enabled: true, Provider: "codex", Binary: "codex", Transport: "headless", Model: "gpt", Effort: "high", Temporary: tc.coder},
				store.ControlRole{Enabled: true, Provider: "claude", Binary: "claude", Transport: "headless", Model: "opus", Temporary: tc.reviewer})
			server.Publish(snap)
			for mode, page := range map[string]string{"live": liveResponse(t, server, "/"), "offline": render(t, Input{Slots: 1, Snapshot: snap})} {
				requireAll(t, mode, dashboardSection(t, page, "active"), coderRow+mark[tc.coder], reviewerRow+mark[tc.reviewer])
				if n := strings.Count(page, `class="agent-roles"`); n != 1 {
					t.Errorf("%s: agent rows = %d, want one", mode, n)
				}
			}
			if got := statusBody(t, serve(t, server, StatusPath)).Agents; got == nil || *got != *snap.Agents {
				t.Errorf("status agents = %+v, want %+v", got, *snap.Agents)
			}
		})
	}
}

func TestConfiguredAgentsIgnoreIssueSettings(t *testing.T) {
	run := slotCodingRun()
	run.ActiveStep.Settings = &store.AgentSettings{Model: "issue-model", Effort: "low"}
	snap := groupedSnapshot(slotAt(30), []store.RunSummary{run})
	snap.Agents = agentSnapshot(
		store.ControlRole{Enabled: true, Provider: "codex", Model: "gpt-5.2", Effort: "high"},
		store.ControlRole{Enabled: true, Provider: "antigravity", Model: "gemini-4-neon", Effort: "medium"}).Agents
	server := NewServer(ServerOptions{Slots: 2})
	server.Publish(snap)
	for mode, page := range map[string]string{
		"live":    liveResponse(t, server, "/"),
		"offline": render(t, Input{Slots: 2, Snapshot: snap}),
	} {
		active := dashboardSection(t, page, "active")
		requireAll(t, mode, active, "<strong>Coder</strong> <span>codex", "gpt-5.2", "high",
			"<strong>Reviewer</strong> <span>antigravity", "gemini-4-neon", "medium")
		if strings.Count(active, "gpt-5.2") != 1 || strings.Contains(active, "issue-model") {
			t.Errorf("%s: repeated or overridden configured roles", mode)
		}
		if strings.Contains(dashboardSection(t, page, "limits"), "agent-roles") {
			t.Errorf("%s: agent roles appear in provider limits", mode)
		}
	}
}
