package config

import (
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

const liveAgentsJSON = `{"repo":"o/r","slots":2,"workflow_skill":"w.md",
	"coder":{"provider":"claude","model":"opus","effort":"high"},
	"reviewer":{"provider":"agy","transport":"acp","model":"gemini","effort":"high","skill":"r.md","max_rounds":5},
	"repository":{"setup_commands":[["npm","ci"]],"checks":[{"name":"test","run":["npm","test"]}]},
	"coder_label_pairs":[{"model":"opus","effort":"high"}]}`

var (
	liveCoder    = AgentSettings{Provider: ProviderClaude, Binary: "claude", Transport: "headless", Model: "opus", Effort: "high"}
	liveReviewer = AgentSettings{Provider: ProviderAntigravity, Binary: "agy", Transport: "acp", Model: "gemini", Effort: "high"}
)

func set(value string) *string { return &value }

func mustSwitch(t *testing.T, live *LiveAgents, role AgentRole, change AgentChange) AgentUpdate {
	t.Helper()
	update, err := live.Switch(role, change)
	if err != nil {
		t.Fatalf("Switch(%s): %v", role, err)
	}
	return update
}

func mustReload(t *testing.T, live *LiveAgents, raw string) AgentUpdate {
	t.Helper()
	update, err := live.Reload(loadFromString(t, raw))
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	return update
}

func checkRoles(t *testing.T, got AgentSnapshot, coder, reviewer RoleSnapshot) {
	t.Helper()
	if got.Coder != coder {
		t.Errorf("coder = %+v, want %+v", got.Coder, coder)
	}
	if got.Reviewer != reviewer {
		t.Errorf("reviewer = %+v, want %+v", got.Reviewer, reviewer)
	}
}

func baselineRole(settings AgentSettings) RoleSnapshot {
	return RoleSnapshot{Enabled: true, Settings: settings}
}

func temporaryRole(settings AgentSettings) RoleSnapshot {
	return RoleSnapshot{Enabled: true, Settings: settings, Temporary: true}
}

func TestLiveAgentsSwitchRolesIndependently(t *testing.T) {
	live := NewLiveAgents(loadFromString(t, liveAgentsJSON))
	checkRoles(t, live.Snapshot(), baselineRole(liveCoder), baselineRole(liveReviewer))

	reviewer := AgentSettings{Provider: ProviderCodex, Binary: "codex", Transport: "headless", Model: "gpt-6.3-astra", Effort: "high"}
	update := mustSwitch(t, live, AgentReviewer, AgentChange{Provider: set("codex"), Model: set("gpt-6.3-astra"), Effort: set("high")})
	if !update.Changed() {
		t.Error("switch reported no change")
	}
	checkRoles(t, update.Before, baselineRole(liveCoder), baselineRole(liveReviewer))
	checkRoles(t, update.After, baselineRole(liveCoder), temporaryRole(reviewer))

	coder := liveCoder
	coder.Effort = "low"
	mustSwitch(t, live, AgentCoder, AgentChange{Effort: set("low")})
	checkRoles(t, live.Snapshot(), temporaryRole(coder), temporaryRole(reviewer))

	if _, err := live.Reset(AgentReviewer); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	checkRoles(t, live.Snapshot(), temporaryRole(coder), baselineRole(liveReviewer))
}

func TestLiveAgentsSwitchTransitions(t *testing.T) {
	custom := filepath.Join(t.TempDir(), "claude-custom")
	for _, tc := range []struct {
		name   string
		role   AgentRole
		change AgentChange
		want   AgentSettings
	}{
		{"provider alone drops the old defaults", AgentReviewer, AgentChange{Provider: set("codex")},
			AgentSettings{Provider: ProviderCodex, Binary: "codex", Transport: "headless"}},
		{"provider keeps only requested fields", AgentCoder, AgentChange{Provider: set("codex"), Effort: set("medium")},
			AgentSettings{Provider: ProviderCodex, Binary: "codex", Transport: "headless", Effort: "medium"}},
		{"provider alias with its transport", AgentCoder, AgentChange{Provider: set(" AGY "), Transport: set("acp")},
			AgentSettings{Provider: ProviderAntigravity, Binary: "agy", Transport: "acp"}},
		{"same provider keeps other fields", AgentReviewer, AgentChange{Provider: set("antigravity"), Model: set("gemini-next")},
			AgentSettings{Provider: ProviderAntigravity, Binary: "agy", Transport: "acp", Model: "gemini-next", Effort: "high"}},
		{"empty values select defaults", AgentReviewer, AgentChange{Binary: set(""), Transport: set(""), Model: set(""), Effort: set("")},
			AgentSettings{Provider: ProviderAntigravity, Binary: "agy", Transport: "headless"}},
		{"program named for the provider in the other role", AgentReviewer, AgentChange{Provider: set("claude"), Binary: set(custom)},
			AgentSettings{Provider: ProviderClaude, Binary: custom, Transport: "headless"}},
		{"default program instead of the configured one", AgentCoder, AgentChange{Binary: set("")},
			AgentSettings{Provider: ProviderClaude, Binary: "claude", Transport: "headless", Model: "opus", Effort: "high"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadFromString(t, liveAgentsJSON)
			cfg.Coder.Binary = custom
			after := mustSwitch(t, NewLiveAgents(cfg), tc.role, tc.change).After
			got := after.Coder
			if tc.role == AgentReviewer {
				got = after.Reviewer
			}
			if want := temporaryRole(tc.want); got != want {
				t.Errorf("%s = %+v, want %+v", tc.role, got, want)
			}
		})
	}
}

func TestLiveAgentsRejectedSwitchChangesNothing(t *testing.T) {
	live := NewLiveAgents(loadFromString(t, liveAgentsJSON))
	mustSwitch(t, live, AgentCoder, AgentChange{Model: set("sonnet")})
	before := live.Snapshot()
	for _, tc := range []struct {
		name   string
		role   AgentRole
		change AgentChange
		want   string
	}{
		{"no settings", AgentCoder, AgentChange{}, "at least one setting"},
		{"unknown role", "planner", AgentChange{Model: set("m")}, "unknown role"},
		{"unknown provider", AgentCoder, AgentChange{Provider: set("other"), Model: set("m")}, "unsupported provider"},
		{"empty provider", AgentCoder, AgentChange{Provider: set("")}, "unsupported provider"},
		{"transport of another provider", AgentReviewer, AgentChange{Provider: set("codex"), Transport: set("acp")}, "unsupported reviewer transport"},
		{"unknown transport", AgentCoder, AgentChange{Model: set("m"), Transport: set("socket")}, "unsupported coder transport"},
		{"program outside the configuration", AgentCoder, AgentChange{Model: set("m"), Binary: set(filepath.Join(t.TempDir(), "claude"))}, "accepted configuration"},
		{"program of another provider", AgentCoder, AgentChange{Binary: set("agy")}, "accepted configuration"},
		{"relative program", AgentReviewer, AgentChange{Binary: set("./agy")}, "accepted configuration"},
		{"model that looks like an option", AgentCoder, AgentChange{Effort: set("low"), Model: set("--settings")}, "not a valid value"},
		{"control character", AgentCoder, AgentChange{Effort: set("hi\ngh")}, "not a valid value"},
		{"oversized value", AgentCoder, AgentChange{Model: set(strings.Repeat("m", maxAgentValueLength+1))}, "not a valid value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := live.Switch(tc.role, tc.change); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Switch error = %v, want %q", err, tc.want)
			}
			if got := live.Snapshot(); got != before {
				t.Errorf("snapshot = %+v, want %+v", got, before)
			}
		})
	}
	if _, err := live.Reset("planner"); err == nil {
		t.Error("Reset accepted an unknown role")
	}
}

func TestLiveAgentsSwitchRejectsRelativeStartupPrograms(t *testing.T) {
	cfg := loadFromString(t, `{"repo":"o/r",
		"coder":{"provider":"claude","binary":"tools/claude","model":"opus"},
		"reviewer":{"provider":"codex","binary":"./codex","model":"gpt"}}`)
	live := NewLiveAgents(cfg)
	start := live.Snapshot()
	check := func(t *testing.T) {
		t.Helper()
		before := live.Snapshot()
		for _, tc := range []struct {
			name   string
			role   AgentRole
			change AgentChange
		}{
			{"reviewer borrows the coder program", AgentReviewer, AgentChange{Provider: set("claude"), Binary: set("tools/claude")}},
			{"coder borrows the reviewer program", AgentCoder, AgentChange{Provider: set("codex"), Binary: set("./codex")}},
			{"coder selects its own program", AgentCoder, AgentChange{Binary: set("tools/claude"), Model: set("sonnet")}},
			{"reviewer selects its own program", AgentReviewer, AgentChange{Provider: set("codex"), Binary: set("./codex"), Model: set("other")}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := live.Switch(tc.role, tc.change); err == nil || !strings.Contains(err.Error(), "absolute path") {
					t.Errorf("Switch error = %v, want a refused relative path", err)
				}
				if got := live.Snapshot(); got != before {
					t.Errorf("snapshot = %+v, want %+v", got, before)
				}
			})
		}
	}
	t.Run("startup settings", check)
	mustSwitch(t, live, AgentCoder, AgentChange{Binary: set("")})
	mustSwitch(t, live, AgentReviewer, AgentChange{Provider: set("agy"), Transport: set("acp")})
	t.Run("temporary settings", check)

	for _, role := range []AgentRole{AgentCoder, AgentReviewer} {
		if _, err := live.Reset(role); err != nil {
			t.Fatalf("Reset(%s): %v", role, err)
		}
	}
	checkRoles(t, live.Snapshot(), start.Coder, start.Reviewer)
}

func TestLiveAgentsNoOpAndReturnToBaseline(t *testing.T) {
	live := NewLiveAgents(loadFromString(t, liveAgentsJSON))
	start := live.Snapshot()
	noop := []func() (AgentUpdate, error){
		func() (AgentUpdate, error) { return live.Switch(AgentCoder, AgentChange{Model: set("opus")}) },
		func() (AgentUpdate, error) {
			return live.Switch(AgentCoder, AgentChange{Provider: set("Claude"), Binary: set("claude"), Transport: set("")})
		},
		func() (AgentUpdate, error) { return live.Reset(AgentCoder) },
		func() (AgentUpdate, error) { return live.Reload(loadFromString(t, liveAgentsJSON)) },
	}
	for i, apply := range noop {
		update, err := apply()
		if err != nil {
			t.Fatalf("no-op %d: %v", i, err)
		}
		if update.Changed() || update.After != start {
			t.Errorf("no-op %d = %+v, want the unchanged %+v", i, update, start)
		}
	}

	change := AgentChange{Model: set("sonnet")}
	first := mustSwitch(t, live, AgentCoder, change)
	if repeated := mustSwitch(t, live, AgentCoder, change); repeated.Changed() || repeated.After != first.After {
		t.Errorf("repeated switch = %+v, want no change", repeated)
	}
	back := mustSwitch(t, live, AgentCoder, AgentChange{Model: set("opus")})
	if !back.Changed() {
		t.Error("return to the baseline reported no change")
	}
	checkRoles(t, back.After, baselineRole(liveCoder), baselineRole(liveReviewer))
}

func TestLiveAgentsReload(t *testing.T) {
	live := NewLiveAgents(loadFromString(t, liveAgentsJSON))
	mustSwitch(t, live, AgentCoder, AgentChange{Provider: set("codex")})
	mustSwitch(t, live, AgentReviewer, AgentChange{Model: set("gemini-next")})

	update := mustReload(t, live, `{"repo":"O/R","slots":9,"coder":{"provider":"codex"},
		"reviewer":{"provider":"claude","model":"sonnet","skill":"other.md","max_rounds":1}}`)
	coder := AgentSettings{Provider: ProviderCodex, Binary: "codex", Transport: "headless"}
	reviewer := AgentSettings{Provider: ProviderClaude, Binary: "claude", Transport: "headless", Model: "sonnet"}
	if !update.Changed() {
		t.Error("reload reported no change")
	}
	checkRoles(t, update.After, baselineRole(coder), baselineRole(reviewer))

	mustSwitch(t, live, AgentCoder, AgentChange{Model: set("gpt")})
	if _, err := live.Reset(AgentCoder); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	checkRoles(t, live.Snapshot(), baselineRole(coder), baselineRole(reviewer))
}

func TestLiveAgentsReloadAcceptsTemporarySettings(t *testing.T) {
	live := NewLiveAgents(loadFromString(t, liveAgentsJSON))
	mustSwitch(t, live, AgentCoder, AgentChange{Model: set("sonnet")})
	update := mustReload(t, live, strings.Replace(liveAgentsJSON, `"model":"opus","effort":"high"},`, `"model":"sonnet","effort":"high"},`, 1))
	if !update.Changed() || update.After.Coder != baselineRole(update.Before.Coder.Settings) {
		t.Errorf("reload = %+v, want the same coder settings as the new baseline", update)
	}
}

func TestLiveAgentsRejectedReloadChangesNothing(t *testing.T) {
	live := NewLiveAgents(loadFromString(t, liveAgentsJSON))
	mustSwitch(t, live, AgentReviewer, AgentChange{Provider: set("codex")})
	before := live.Snapshot()
	const validCoder = `{"provider":"claude","model":"sonnet"}`
	for _, tc := range []struct {
		name string
		cfg  *Config
		want string
	}{
		{"missing file", nil, "no configuration"},
		{"another repository", loadFromString(t, `{"repo":"o/other","coder":`+validCoder+`,"reviewer":"agy"}`), "names repository"},
		{"reviewer removed", loadFromString(t, `{"repo":"o/r","coder":`+validCoder+`}`), "needs a restart"},
		{"valid coder with an invalid reviewer", loadFromString(t, `{"repo":"o/r","coder":`+validCoder+`,"reviewer":"other"}`), "reload reviewer: unsupported provider"},
		{"invalid transport", &Config{Repo: "o/r", Coder: AgentConfig{Provider: "claude", Transport: "acp"}, Reviewer: &ReviewerConfig{AgentConfig: AgentConfig{Provider: "agy"}}}, "unsupported coder transport"},
		{"relative program", loadFromString(t, `{"repo":"o/r","coder":`+validCoder+`,"reviewer":{"provider":"codex","binary":"tools/codex"}}`), "absolute path"},
		{"invalid model", loadFromString(t, `{"repo":"o/r","coder":`+validCoder+`,"reviewer":{"provider":"codex","model":"-m"}}`), "not a valid value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := live.Reload(tc.cfg); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Reload error = %v, want %q", err, tc.want)
			}
			if got := live.Snapshot(); got != before {
				t.Errorf("snapshot = %+v, want %+v", got, before)
			}
		})
	}
}

func TestLiveAgentsDisabledReviewerStaysDisabled(t *testing.T) {
	live := NewLiveAgents(loadFromString(t, `{"repo":"o/r","coder":"claude","reviewer":{"model":"m"}}`))
	before := live.Snapshot()
	if before.Reviewer != (RoleSnapshot{}) {
		t.Errorf("reviewer = %+v, want a disabled role", before.Reviewer)
	}
	if _, err := live.Switch(AgentReviewer, AgentChange{Provider: set("codex")}); err == nil {
		t.Error("Switch enabled the reviewer")
	}
	if _, err := live.Reset(AgentReviewer); err == nil {
		t.Error("Reset accepted a disabled reviewer")
	}
	if _, err := live.Reload(loadFromString(t, liveAgentsJSON)); err == nil {
		t.Error("Reload enabled the reviewer")
	}
	if got := live.Snapshot(); got != before {
		t.Errorf("snapshot = %+v, want %+v", got, before)
	}
}

func TestLiveAgentsKeepInputsAndFactoriesApart(t *testing.T) {
	cfg, other := loadFromString(t, liveAgentsJSON), loadFromString(t, `{"repo":"o/second","coder":"codex"}`)
	live, second := NewLiveAgents(cfg), NewLiveAgents(other)
	secondStart := second.Snapshot()
	mustSwitch(t, live, AgentCoder, AgentChange{Provider: set("codex"), Model: set("gpt")})
	held := live.Snapshot()
	heldCopy := held

	candidate := loadFromString(t, strings.Replace(liveAgentsJSON, `"gemini"`, `"gemini-next"`, 1))
	want := loadFromString(t, strings.Replace(liveAgentsJSON, `"gemini"`, `"gemini-next"`, 1))
	if _, err := live.Reload(candidate); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	mustSwitch(t, live, AgentReviewer, AgentChange{Provider: set("claude")})
	if held != heldCopy {
		t.Errorf("earlier snapshot = %+v, want %+v", held, heldCopy)
	}
	if !reflect.DeepEqual(cfg, loadFromString(t, liveAgentsJSON)) || !reflect.DeepEqual(candidate, want) {
		t.Error("live changes altered an input configuration")
	}

	candidate.Reviewer.Model = "edited later"
	if _, err := live.Reset(AgentReviewer); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if got := live.Snapshot().Reviewer.Settings.Model; got != "gemini-next" {
		t.Errorf("accepted reviewer model = %q, want the value at reload", got)
	}
	if got := second.Snapshot(); got != secondStart {
		t.Errorf("second factory = %+v, want %+v", got, secondStart)
	}
}

func TestLiveAgentsConcurrentChangesStayWhole(t *testing.T) {
	live := NewLiveAgents(loadFromString(t, liveAgentsJSON))
	var wg sync.WaitGroup
	for _, name := range []string{"a", "b", "c", "d"} {
		wg.Add(2)
		go func(name string) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				if _, err := live.Switch(AgentCoder, AgentChange{Model: &name, Effort: &name}); err != nil {
					t.Errorf("Switch: %v", err)
				}
			}
		}(name)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				got := live.Snapshot().Coder.Settings
				if got != liveCoder && got.Model != got.Effort {
					t.Errorf("snapshot mixes two changes: %+v", got)
				}
			}
		}()
	}
	wg.Wait()
}

func TestLiveAgentsReloadChecksItsRequestLast(t *testing.T) {
	live := NewLiveAgents(loadFromString(t, liveAgentsJSON))
	before, late := live.Snapshot(), errors.New("late")
	cfg := loadFromString(t, strings.Replace(liveAgentsJSON, "gemini", "other", 1))
	if _, err := live.Reload(cfg, func() error { return late }); !errors.Is(err, late) || live.Snapshot() != before {
		t.Fatalf("late reload = %v, settings %+v", err, live.Snapshot())
	}
	if update, err := live.Reload(cfg, func() error { return nil }); err != nil || !update.Changed() {
		t.Fatalf("timely reload = %+v, %v", update, err)
	}
}

func TestLiveAgentsNotifyAfterAcceptedChanges(t *testing.T) {
	live := NewLiveAgents(loadFromString(t, liveAgentsJSON))
	calls := 0
	live.Notify(func(AgentSnapshot) { calls++ })
	var observed AgentSnapshot
	live.Notify(func(snapshot AgentSnapshot) { observed = snapshot })
	if calls != 1 {
		t.Fatalf("baseline notifications = %d", calls)
	}
	calls = 0
	mustSwitch(t, live, AgentCoder, AgentChange{Model: set("haiku")})
	mustSwitch(t, live, AgentCoder, AgentChange{Model: set("haiku")})
	if _, err := live.Switch(AgentCoder, AgentChange{Provider: set("unknown")}); err == nil || calls != 1 {
		t.Fatalf("notifications = %d, %v", calls, err)
	}
	if observed != live.Snapshot() || !observed.Coder.Temporary {
		t.Fatalf("second observer = %+v, want %+v", observed, live.Snapshot())
	}
	if _, err := live.Reset(AgentCoder); err != nil || calls != 2 {
		t.Fatalf("notifications after the reset = %d, %v", calls, err)
	}
}

func TestRestartSettingsNamesOnlyFixedFields(t *testing.T) {
	running := loadFromString(t, liveAgentsJSON)
	same := loadFromString(t, liveAgentsJSON)
	same.Coder = AgentConfig{Provider: "codex", Model: "m", Effort: "low", Skill: same.Coder.Skill}
	same.Slots = same.EffectiveSlots()
	same.Repo = strings.ToUpper(same.Repo)
	if got := RestartSettings(running, same); len(got) != 0 {
		t.Fatalf("live fields need a restart: %v", got)
	}
	changed := loadFromString(t, liveAgentsJSON)
	changed.Coder.Skill, changed.Reviewer.Skill = "a.md", "b.md"
	changed.Reviewer.MaxRounds = running.Reviewer.EffectiveMaxRounds() + 1
	changed.Slots = running.EffectiveSlots() + 1
	got := RestartSettings(running, changed)
	slices.Sort(got)
	if want := []string{"coder.skill", "reviewer.max_rounds", "reviewer.skill", "slots"}; !slices.Equal(got, want) {
		t.Fatalf("restart settings = %v, want %v", got, want)
	}
}

func TestLiveAgentsSignalAcceptedChanges(t *testing.T) {
	live := NewLiveAgents(loadFromString(t, liveAgentsJSON))
	signaled := func(changes <-chan struct{}) bool {
		select {
		case <-changes:
			return true
		default:
			return false
		}
	}
	first := live.Changes()
	mustSwitch(t, live, AgentReviewer, AgentChange{Provider: set("agy")})
	if _, err := live.Switch(AgentReviewer, AgentChange{Provider: set("unknown")}); err == nil {
		t.Fatal("an unknown provider was accepted")
	}
	if signaled(first) {
		t.Fatal("a request without effect signaled a change")
	}
	mustSwitch(t, live, AgentReviewer, AgentChange{Provider: set("codex")})
	second := live.Changes()
	if !signaled(first) || signaled(second) {
		t.Fatal("a switch must signal earlier readers only")
	}
	if _, err := live.Reset(AgentReviewer); err != nil || !signaled(second) {
		t.Fatalf("reset = %v without a signal", err)
	}
	third := live.Changes()
	mustReload(t, live, strings.Replace(liveAgentsJSON, "gemini", "other", 1))
	if !signaled(third) {
		t.Fatal("a reload gave no signal")
	}
}

func TestLiveAgentsHoldExcludesChanges(t *testing.T) {
	live := NewLiveAgents(loadFromString(t, liveAgentsJSON))
	mustSwitch(t, live, AgentReviewer, AgentChange{Effort: set("low")})
	want := live.Snapshot()
	cause := errors.New("not started")
	err := live.Hold(func(got AgentSnapshot) error {
		if got != want {
			t.Errorf("held settings = %+v, want %+v", got, want)
		}
		if live.mu.TryLock() {
			live.mu.Unlock()
			t.Error("the settings can change while they are held")
		}
		return cause
	})
	if !errors.Is(err, cause) {
		t.Fatalf("Hold = %v, want %v", err, cause)
	}
	mustSwitch(t, live, AgentReviewer, AgentChange{Effort: set("high")})
}

func TestLiveAgentsCheckPreconditionsUnderTheLock(t *testing.T) {
	for name, mutate := range map[string]func(*LiveAgents, func() error) (AgentUpdate, error){
		"switch": func(live *LiveAgents, check func() error) (AgentUpdate, error) {
			return live.Switch(AgentReviewer, AgentChange{Provider: set("codex")}, check)
		},
		"reset": func(live *LiveAgents, check func() error) (AgentUpdate, error) {
			return live.Reset(AgentReviewer, check)
		},
	} {
		t.Run(name, func(t *testing.T) {
			live := NewLiveAgents(loadFromString(t, liveAgentsJSON))
			mustSwitch(t, live, AgentReviewer, AgentChange{Effort: set("low")})
			before, accepted, current, changes := live.Snapshot(), live.accepted, live.current, live.Changes()
			expired := errors.New("expired")
			var result error
			calls := 0
			check := func() error {
				calls++
				if live.mu.TryLock() {
					live.mu.Unlock()
					t.Error("the precondition ran without the settings lock")
				}
				return result
			}
			result = expired
			if update, err := mutate(live, check); !errors.Is(err, expired) || update != (AgentUpdate{}) || calls != 1 {
				t.Fatalf("refused change = %+v, %v after %d checks", update, err, calls)
			}
			if live.Snapshot() != before || live.accepted != accepted || live.current != current || live.Changes() != changes {
				t.Fatalf("a refused change left %+v, want %+v", live.Snapshot(), before)
			}
			result = nil
			if update, err := mutate(live, check); err != nil || !update.Changed() || live.Changes() == changes {
				t.Fatalf("timely change = %+v, %v", update, err)
			}
		})
	}
}

func TestLiveAgentsCountEffectiveChangesPerRole(t *testing.T) {
	live := NewLiveAgents(loadFromString(t, liveAgentsJSON))
	want := func(step string, revision, coder, reviewer uint64) {
		t.Helper()
		got := live.Snapshot()
		if got.Revision != revision || got.Generation(AgentCoder) != coder || got.Generation(AgentReviewer) != reviewer {
			t.Fatalf("%s: revision %d, coder %d, reviewer %d; want %d, %d, %d", step,
				got.Revision, got.Generation(AgentCoder), got.Generation(AgentReviewer), revision, coder, reviewer)
		}
	}
	want("start", 0, 0, 0)
	mustSwitch(t, live, AgentCoder, AgentChange{Effort: set("high")})
	want("same coder settings", 0, 0, 0)
	mustSwitch(t, live, AgentReviewer, AgentChange{Effort: set("low")})
	want("reviewer switch", 1, 0, 1)
	mustSwitch(t, live, AgentCoder, AgentChange{Effort: set("low")})
	want("coder switch", 2, 1, 1)
	mustSwitch(t, live, AgentCoder, AgentChange{Effort: set("high")})
	want("coder switch back", 3, 2, 1)
	if _, err := live.Switch(AgentCoder, AgentChange{Provider: set("unknown")}); err == nil {
		t.Fatal("an unknown provider was accepted")
	}
	want("refused switch", 3, 2, 1)
	mustSwitch(t, live, AgentCoder, AgentChange{Effort: set("medium")})
	want("temporary coder", 4, 3, 1)
	mustReload(t, live, strings.Replace(strings.Replace(liveAgentsJSON, `"model":"opus","effort":"high"},`, `"model":"opus","effort":"medium"},`, 1), `"model":"gemini","effort":"high"`, `"model":"gemini","effort":"low"`, 1))
	want("reload of the effective settings", 5, 3, 1)
	mustReload(t, live, liveAgentsJSON)
	want("reload of both roles", 6, 4, 2)
}
