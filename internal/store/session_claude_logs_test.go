package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const claudeTestModel = "claude-opus-5-5"

func writeClaudeTestLog(t *testing.T, home, rel string, lines ...string) string {
	t.Helper()
	path := filepath.Join(home, claudeProjectsDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func claudeTestLine(t *testing.T, entry map[string]any) string {
	t.Helper()
	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func claudeTestHead(t *testing.T, session, agent, cwd string) string {
	t.Helper()
	entry := map[string]any{"type": "user", "timestamp": "2027-01-01T09:00:00Z", "sessionId": session, "cwd": cwd,
		"message": map[string]any{"role": "user", "content": privateSessionText}}
	if agent != "" {
		entry["agentId"] = agent
		entry["isSidechain"] = true
	}
	return claudeTestLine(t, entry)
}

func claudeTestMessage(t *testing.T, id string, input int64) string {
	t.Helper()
	return claudeTestLine(t, map[string]any{"type": "assistant", "timestamp": "2027-01-01T09:01:00Z",
		"message": map[string]any{"id": id, "model": claudeTestModel, "usage": map[string]any{"input_tokens": input, "output_tokens": 0}}})
}

func claudeTestTotal(t *testing.T, input int64) string {
	t.Helper()
	return claudeTestLine(t, map[string]any{"type": "cost-state", "modelUsage": map[string]any{claudeTestModel: map[string]any{
		"inputTokens": input, "outputTokens": 0, "cacheReadInputTokens": 0, "cacheCreationInputTokens": 0, "costUSD": float64(input) / 100}}})
}

func readClaudeTestTree(t *testing.T, home, id string) ClaudeSessionUsage {
	t.Helper()
	usage, err := ReadClaudeSessionTreeUsage(home, id, allowCodexTestFolder)
	if err != nil {
		t.Fatalf("ReadClaudeSessionTreeUsage(%s): %v", id, err)
	}
	return usage
}

func wantClaudeTestTree(t *testing.T, usage ClaudeSessionUsage, root string, input int64, partial, costKnown bool) {
	t.Helper()
	if usage.RootID != root || usage.Partial != partial || len(usage.Usage) != 1 {
		t.Fatalf("usage = %s %s, want root %s partial %t", usage.RootID, describeSessionLogUsage(usage.SessionLogUsage), root, partial)
	}
	got := usage.Usage[0]
	if *got.InputTokens != input || (got.CostUSD != nil) != costKnown {
		t.Fatalf("usage = %s, want input %d with known cost %t", describeSessionLogUsage(usage.SessionLogUsage), input, costKnown)
	}
}

func TestClaudeHome(t *testing.T) {
	base := t.TempDir()
	noHome := func() (string, error) { return "", errors.New("no home") }
	home, err := ClaudeHome(func(string) string { return filepath.Join(base, "custom") + string(filepath.Separator) }, noHome)
	if err != nil || home != filepath.Join(base, "custom") {
		t.Fatalf("ClaudeHome with %s = %q, %v", claudeConfigVariable, home, err)
	}
	if _, err := ClaudeHome(func(string) string { return "relative" }, noHome); !errors.Is(err, ErrRelativeClaudeHome) {
		t.Fatalf("relative %s: %v", claudeConfigVariable, err)
	}
	unset := func(string) string { return "" }
	home, err = ClaudeHome(unset, func() (string, error) { return base, nil })
	if err != nil || home != filepath.Join(base, ".claude") {
		t.Fatalf("default home = %q, %v", home, err)
	}
	if _, err := ClaudeHome(unset, noHome); err == nil {
		t.Fatal("ClaudeHome without a user home succeeded")
	}
}

func TestListClaudeLogsFindsRootAndSubagentLogs(t *testing.T) {
	home := t.TempDir()
	want := []string{
		writeClaudeTestLog(t, home, "-work-a/root.jsonl"),
		writeClaudeTestLog(t, home, "-work-a/root/subagents/agent-one.jsonl"),
		writeClaudeTestLog(t, home, "C--Users-dev-b/other.jsonl"),
	}
	for _, rel := range []string{
		"top.jsonl",
		"-work-a/notes.txt",
		"-work-a/bad.id.jsonl",
		"-work-a/root/notes.jsonl",
		"-work-a/root/tools/agent-two.jsonl",
		"-work-a/root/subagents/notes.jsonl",
		"-work-a/root/subagents/deeper/agent-three.jsonl",
		"-work-a/bad.dir/subagents/agent-four.jsonl",
	} {
		writeClaudeTestLog(t, home, rel)
	}
	if err := os.MkdirAll(filepath.Join(home, claudeProjectsDir, "-work-a", "dir.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	logs, err := ListClaudeLogs(home)
	if err != nil {
		t.Fatal(err)
	}
	for i, path := range want {
		if want[i], err = filepath.EvalSymlinks(path); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(want)
	if !reflect.DeepEqual(logs.Paths, want) || logs.UnreadableDirs != 0 {
		t.Fatalf("logs = %q (%d unreadable), want %q", logs.Paths, logs.UnreadableDirs, want)
	}
	empty, err := ListClaudeLogs(filepath.Join(home, "missing"))
	if err != nil || len(empty.Paths) != 0 {
		t.Fatalf("missing home = %v, %v", empty, err)
	}
}

func TestReadClaudeSessionTreeUsageNeverAddsChildUsageToRootTotals(t *testing.T) {
	home := t.TempDir()
	root := writeClaudeTestLog(t, home, "-work-a/root.jsonl",
		claudeTestHead(t, "root", "", "/work/a"), claudeTestMessage(t, "msg_root", 60), claudeTestTotal(t, 100))
	writeClaudeTestLog(t, home, "-work-a/root/subagents/agent-one.jsonl",
		claudeTestHead(t, "root", "one", "/work/b"), claudeTestMessage(t, "msg_child", 40), claudeTestMessage(t, "msg_late", 30))
	for _, start := range []string{"root", "agent-one"} {
		wantClaudeTestTree(t, readClaudeTestTree(t, home, start), "root", 100, false, true)
	}
	f, err := os.OpenFile(root, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(claudeTestTotal(t, 130) + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	wantClaudeTestTree(t, readClaudeTestTree(t, home, "agent-one"), "root", 130, false, true)
}

func TestReadClaudeSessionTreeUsageWithoutTotalsCountsChildMessagesOnce(t *testing.T) {
	home := t.TempDir()
	writeClaudeTestLog(t, home, "-work-a/root.jsonl",
		claudeTestHead(t, "root", "", "/work/a"), claudeTestMessage(t, "msg_root", 100))
	writeClaudeTestLog(t, home, "-work-a/root/subagents/agent-one.jsonl",
		claudeTestHead(t, "root", "one", "/work/a"), claudeTestMessage(t, "msg_root", 100), claudeTestMessage(t, "msg_child", 40), claudeTestTotal(t, 900))
	writeClaudeTestLog(t, home, "-work-a/root/subagents/agent-two.jsonl",
		claudeTestHead(t, "root", "two", "/work/a"), claudeTestMessage(t, "msg_two", 7))
	if err := os.Chmod(filepath.Join(home, claudeProjectsDir, "-work-a", "root", "subagents", "agent-two.jsonl"), 0); err != nil {
		t.Fatal(err)
	}
	usage := readClaudeTestTree(t, home, "root")
	if _, err := os.ReadFile(filepath.Join(home, claudeProjectsDir, "-work-a", "root", "subagents", "agent-two.jsonl")); err != nil {
		wantClaudeTestTree(t, usage, "root", 140, true, false)
		return
	}
	wantClaudeTestTree(t, usage, "root", 147, true, false)
}

func TestReadClaudeSessionTreeUsageJudgesTheRootForkByRootEntriesAlone(t *testing.T) {
	home := t.TempDir()
	writeClaudeTestLog(t, home, "-work-a/root.jsonl", claudeTestHead(t, "root", "", "/work/a"),
		`{"type":"assistant","timestamp":"2027-01-01T09:01:00Z","requestRef":"req_root","message":{"id":"msg_root","model":"claude-opus-5-5","usage":{"input_tokens":100,"output_tokens":0}}}`)
	writeClaudeTestLog(t, home, "-work-a/root/subagents/agent-one.jsonl", claudeTestHead(t, "root", "one", "/work/a"),
		`{"type":"api-request","id":"req_child"}`,
		`{"type":"assistant","timestamp":"2027-01-01T09:02:00Z","requestRef":"req_child","message":{"id":"msg_child","model":"claude-opus-5-5","usage":{"input_tokens":40,"output_tokens":0}}}`,
		`{"type":"assistant","timestamp":"2027-01-01T09:03:00Z","requestRef":"req_root","message":{"id":"msg_root","model":"claude-opus-5-5","usage":{"input_tokens":100,"output_tokens":0}}}`)
	wantClaudeTestTree(t, readClaudeTestTree(t, home, "root"), "root", 140, true, false)
}

func TestReadClaudeSessionTreeUsageExcludesInheritedForkWithoutTotals(t *testing.T) {
	home := t.TempDir()
	writeClaudeTestLog(t, home, "-work-a/fork.jsonl", claudeTestHead(t, "fork", "", "/work/a"),
		`{"type":"assistant","timestamp":"2027-01-01T09:01:00Z","requestRef":"req_original","message":{"id":"msg_copied","model":"claude-opus-5-5","usage":{"input_tokens":500,"output_tokens":0}}}`,
		`{"type":"api-request","id":"req_local"}`,
		`{"type":"assistant","timestamp":"2027-01-01T09:02:00Z","requestRef":"req_local","message":{"id":"msg_local","model":"claude-opus-5-5","usage":{"input_tokens":30,"output_tokens":0}}}`)
	writeClaudeTestLog(t, home, "-work-a/fork/subagents/agent-one.jsonl", claudeTestHead(t, "fork", "one", "/work/a"),
		`{"type":"api-request","id":"req_child"}`,
		`{"type":"assistant","timestamp":"2027-01-01T09:03:00Z","requestRef":"req_child","message":{"id":"msg_child","model":"claude-opus-5-5","usage":{"input_tokens":7,"output_tokens":0}}}`,
		`{"type":"assistant","timestamp":"2027-01-01T09:04:00Z","requestRef":"req_child","message":{"id":"msg_copied","model":"claude-opus-5-5","usage":{"input_tokens":500,"output_tokens":0}}}`)
	wantClaudeTestTree(t, readClaudeTestTree(t, home, "fork"), "fork", 37, true, false)
}

func TestReadClaudeSessionTreeUsageExcludesInheritedForkUsage(t *testing.T) {
	home := t.TempDir()
	writeClaudeTestLog(t, home, "-work-example/synthetic-fork.jsonl", strings.TrimSuffix(claudeFixtureText(t, "inherited-fork.jsonl"), "\n"))
	writeClaudeTestLog(t, home, "-work-example/synthetic-original.jsonl",
		claudeTestHead(t, "synthetic-original", "", "/work/example"), claudeTestTotal(t, 500))
	usage := readClaudeTestTree(t, home, "synthetic-fork")
	if usage.RootID != "synthetic-fork" {
		t.Fatalf("root = %s", usage.RootID)
	}
	assertClaudeUsage(t, usage.SessionLogUsage, claudeInheritedForkUsage)
}

var claudeInheritedForkUsage = SessionLogUsage{Partial: true, Usage: []SessionUsage{
	{Day: "2027-01-01", Model: claudeTestModel, SessionTokens: claudeSessionTokens(30, 10, 20, 0)},
	{Day: "2027-01-02", Model: claudeTestModel, SessionTokens: claudeSessionTokens(15, 5, 0, 0), CostUSD: sessionCost(0.5)},
}}

func TestClaudeForkCountsOnlyProvablyLocalUsageBeforeFirstTotal(t *testing.T) {
	assertClaudeUsage(t, mustReadClaudeTotalsFixture(t, "inherited-fork.jsonl"), claudeInheritedForkUsage)
}

func TestClaudeForkWithoutTotalsKeepsIncompleteRootEvidence(t *testing.T) {
	home := t.TempDir()
	writeClaudeTestLog(t, home, "-work-a/fork.jsonl", claudeTestHead(t, "fork", "", "/work/a"),
		`{"type":"assistant","requestRef":"req_original","message":{"id":"msg_old","model":"claude-opus-5-5"}}`,
		`{"type":"api-request","id":"req_local"}`,
		`{"type":"assistant","requestRef":"req_local","message":{"id":"msg_new","model":"claude-opus-5-5"}}`,
		claudeTestMessage(t, "msg_new", 10))
	writeClaudeTestLog(t, home, "-work-a/fork/subagents/agent-one.jsonl", claudeTestHead(t, "fork", "one", "/work/a"),
		`{"type":"api-request","id":"req_original"}`,
		`{"type":"assistant","timestamp":"2027-01-01T09:00:00Z","requestRef":"req_original","message":{"id":"msg_old","model":"claude-opus-5-5","usage":{"input_tokens":500,"output_tokens":0}}}`,
		`{"type":"api-request","id":"req_child"}`,
		`{"type":"assistant","timestamp":"2027-01-01T09:01:00Z","requestRef":"req_child","message":{"id":"msg_child","model":"claude-opus-5-5","usage":{"input_tokens":7,"output_tokens":0}}}`)
	wantClaudeTestTree(t, readClaudeTestTree(t, home, "fork"), "fork", 17, true, false)
}

func TestClaudeForkEvidenceSurvivesIncompleteMessages(t *testing.T) {
	for name, edit := range map[string]func(map[string]any){
		"missing timestamp":  func(entry map[string]any) { delete(entry, "timestamp") },
		"invalid timestamp":  func(entry map[string]any) { entry["timestamp"] = "invalid" },
		"missing usage":      func(entry map[string]any) { delete(entry["message"].(map[string]any), "usage") },
		"invalid usage":      func(entry map[string]any) { entry["message"].(map[string]any)["usage"] = "invalid" },
		"missing message ID": func(entry map[string]any) { delete(entry["message"].(map[string]any), "id") },
	} {
		for _, ref := range []string{"req_original_1", "req_local_1"} {
			t.Run(ref+"/"+name, func(t *testing.T) {
				lines := strings.Split(strings.TrimSpace(claudeFixtureText(t, "inherited-fork.jsonl")), "\n")
				for i, line := range lines {
					var entry map[string]any
					if err := json.Unmarshal([]byte(line), &entry); err != nil {
						t.Fatal(err)
					}
					if entry["requestRef"] == ref {
						edit(entry)
						lines[i] = claudeTestLine(t, entry)
					}
				}
				want := claudeInheritedForkUsage
				if ref == "req_local_1" {
					want.Usage = want.Usage[1:]
				}
				assertClaudeUsage(t, mustReadClaudeUsage(t, strings.Join(lines, "\n")), want)
			})
		}
	}
}

func TestClaudeForkDefersModelKnownOnlyFromIncompleteHistory(t *testing.T) {
	log := strings.Join([]string{
		`{"type":"assistant","requestRef":"req_original","message":{"id":"msg_old","model":"claude-sonnet-5-5","usage":"invalid"}}`,
		`{"type":"api-request","id":"req_local"}`,
		`{"type":"assistant","timestamp":"2027-01-01T09:00:00Z","requestRef":"req_local","message":{"id":"msg_new","model":"claude-opus-5-5","usage":{"input_tokens":10,"output_tokens":0}}}`,
		claudeTestTotal(t, 10),
		`{"type":"cost-state","modelUsage":{"claude-sonnet-5-5":{"inputTokens":500,"outputTokens":0,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":7}}}`,
	}, "\n")
	assertClaudeUsage(t, mustReadClaudeUsage(t, log), SessionLogUsage{Partial: true, Usage: []SessionUsage{
		{Day: "2027-01-01", Model: claudeTestModel, SessionTokens: claudeSessionTokens(10, 0, 0, 0)},
	}})
}

func TestClaudeMatchedRequestsKeepTheZeroBaseline(t *testing.T) {
	log := strings.Join([]string{
		`{"type":"api-request","id":"req_1"}`,
		`{"type":"assistant","timestamp":"2027-01-01T09:00:00Z","requestRef":"req_1","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":40,"output_tokens":0}}}`,
		claudeTestTotal(t, 40),
	}, "\n")
	assertClaudeUsage(t, mustReadClaudeUsage(t, log), SessionLogUsage{Usage: []SessionUsage{
		{Day: "2027-01-01", Model: claudeTestModel, SessionTokens: claudeSessionTokens(40, 0, 0, 0), CostUSD: sessionCost(0.4)},
	}})
}

func TestClaudeForkWithoutFirstCostKeepsLaterCostUnknown(t *testing.T) {
	log := strings.Join([]string{
		`{"type":"assistant","timestamp":"2027-01-01T09:00:00Z","requestRef":"req_original","message":{"id":"msg_0","model":"claude-opus-5-5","usage":{"input_tokens":500,"output_tokens":0}}}`,
		`{"type":"api-request","id":"req_local"}`,
		`{"type":"assistant","timestamp":"2027-01-01T09:05:00Z","requestRef":"req_local","message":{"id":"msg_local","model":"claude-opus-5-5","usage":{"input_tokens":10,"output_tokens":0}}}`,
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":510,"outputTokens":0,"cacheReadInputTokens":0,"cacheCreationInputTokens":0}}}`,
		`{"type":"assistant","timestamp":"2027-01-02T09:00:00Z","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":40,"output_tokens":0}}}`,
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":550,"outputTokens":0,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":9}}}`,
	}, "\n")
	assertClaudeUsage(t, mustReadClaudeUsage(t, log), SessionLogUsage{Partial: true, Usage: []SessionUsage{
		{Day: "2027-01-01", Model: claudeTestModel, SessionTokens: claudeSessionTokens(10, 0, 0, 0)},
		{Day: "2027-01-02", Model: claudeTestModel, SessionTokens: claudeSessionTokens(40, 0, 0, 0)},
	}})
}

func TestClaudeUnmatchedRequestAloneKeepsTheZeroBaseline(t *testing.T) {
	logs := map[string][]string{
		"missing request entry": {
			`{"type":"api-request","id":"req_1"}`,
			`{"type":"assistant","timestamp":"2027-01-01T09:00:00Z","requestRef":"req_1","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":30,"output_tokens":0}}}`,
			`{"type":"assistant","timestamp":"2027-01-01T09:01:00Z","requestRef":"req_missing","message":{"id":"msg_2","model":"claude-opus-5-5","usage":{"input_tokens":10,"output_tokens":0}}}`,
		},
		"incomplete unmatched reference alone": {
			`{"type":"assistant","requestRef":"req_missing","message":{"id":"msg_missing","model":"claude-opus-5-5"}}`,
			claudeTestMessage(t, "msg_1", 40),
		},
		"no request entries": {
			`{"type":"assistant","timestamp":"2027-01-01T09:00:00Z","requestRef":"req_1","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":30,"output_tokens":0}}}`,
			`{"type":"assistant","timestamp":"2027-01-01T09:01:00Z","requestRef":"req_2","message":{"id":"msg_2","model":"claude-opus-5-5","usage":{"input_tokens":10,"output_tokens":0}}}`,
		},
	}
	for name, lines := range logs {
		t.Run(name+" with totals", func(t *testing.T) {
			assertClaudeUsage(t, mustReadClaudeUsage(t, strings.Join(append(slices.Clone(lines), claudeTestTotal(t, 40)), "\n")), SessionLogUsage{Usage: []SessionUsage{
				{Day: "2027-01-01", Model: claudeTestModel, SessionTokens: claudeSessionTokens(40, 0, 0, 0), CostUSD: sessionCost(0.4)},
			}})
		})
		t.Run(name+" without totals", func(t *testing.T) {
			assertClaudeUsage(t, mustReadClaudeUsage(t, strings.Join(lines, "\n")), SessionLogUsage{Partial: true, Usage: []SessionUsage{
				{Day: "2027-01-01", Model: claudeTestModel, SessionTokens: claudeSessionTokens(40, 0, 0, 0)},
			}})
		})
	}
}

func TestClaudeForkModelMissingFromFirstTotalTakesItsBaselineLater(t *testing.T) {
	for name, sonnetEntry := range map[string]string{
		"unreadable": `,"claude-sonnet-5-5":{"inputTokens":"unreadable"}`,
		"omitted":    "",
	} {
		t.Run(name, func(t *testing.T) {
			assertClaudeForkModelTakesItsBaselineLater(t, sonnetEntry)
		})
	}
}

func assertClaudeForkModelTakesItsBaselineLater(t *testing.T, sonnetEntry string) {
	t.Helper()
	log := strings.Join([]string{
		`{"type":"assistant","timestamp":"2027-01-01T08:00:00Z","requestRef":"req_original","message":{"id":"msg_0","model":"claude-sonnet-5-5","usage":{"input_tokens":300,"output_tokens":0}}}`,
		`{"type":"api-request","id":"req_1"}`,
		`{"type":"assistant","timestamp":"2027-01-01T09:00:00Z","requestRef":"req_1","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":10,"output_tokens":0}}}`,
		`{"type":"api-request","id":"req_2"}`,
		`{"type":"assistant","timestamp":"2027-01-01T09:01:00Z","requestRef":"req_2","message":{"id":"msg_2","model":"claude-sonnet-5-5","usage":{"input_tokens":20,"output_tokens":0}}}`,
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":510,"outputTokens":0,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":5}` + sonnetEntry + `}}`,
		`{"type":"user","timestamp":"2027-01-02T09:00:00Z"}`,
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":530,"outputTokens":0,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":7},"claude-sonnet-5-5":{"inputTokens":820,"outputTokens":0,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":8}}}`,
		`{"type":"user","timestamp":"2027-01-03T09:00:00Z"}`,
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":540,"outputTokens":0,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":8},"claude-sonnet-5-5":{"inputTokens":827,"outputTokens":0,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":10}}}`,
	}, "\n")
	assertClaudeUsage(t, mustReadClaudeUsage(t, log), SessionLogUsage{Partial: true, Usage: []SessionUsage{
		{Day: "2027-01-01", Model: claudeTestModel, SessionTokens: claudeSessionTokens(10, 0, 0, 0)},
		{Day: "2027-01-01", Model: "claude-sonnet-5-5", SessionTokens: claudeSessionTokens(20, 0, 0, 0)},
		{Day: "2027-01-02", Model: claudeTestModel, SessionTokens: claudeSessionTokens(20, 0, 0, 0), CostUSD: sessionCost(2)},
		{Day: "2027-01-03", Model: claudeTestModel, SessionTokens: claudeSessionTokens(10, 0, 0, 0), CostUSD: sessionCost(1)},
		{Day: "2027-01-03", Model: "claude-sonnet-5-5", SessionTokens: claudeSessionTokens(7, 0, 0, 0), CostUSD: sessionCost(2)},
	}})
}

func TestClaudeForkWithoutTotalsCountsOnlyLocalMessages(t *testing.T) {
	log := strings.Join([]string{
		`{"type":"assistant","timestamp":"2027-01-01T09:00:00Z","requestRef":"req_original","message":{"id":"msg_0","model":"claude-opus-5-5","usage":{"input_tokens":500,"output_tokens":0}}}`,
		`{"type":"api-request","id":"req_1"}`,
		`{"type":"assistant","timestamp":"2027-01-01T09:01:00Z","requestRef":"req_1","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":40,"output_tokens":0}}}`,
	}, "\n")
	assertClaudeUsage(t, mustReadClaudeUsage(t, log), SessionLogUsage{Partial: true, Usage: []SessionUsage{
		{Day: "2027-01-01", Model: claudeTestModel, SessionTokens: claudeSessionTokens(40, 0, 0, 0)},
	}})
}

func TestSelectClaudeFolderSessionsMatchTheInitialFolderExactly(t *testing.T) {
	home := t.TempDir()
	summary := `{"type":"summary","summary":"` + privateSessionText + `"}`
	writeClaudeTestLog(t, home, "-work-a-b/dash.jsonl", claudeTestHead(t, "dash", "", "/work/a-b"), claudeTestTotal(t, 10))
	writeClaudeTestLog(t, home, "-work-a-b/nested.jsonl", summary, claudeTestHead(t, "nested", "", "/work/a/b"), claudeTestTotal(t, 20))
	writeClaudeTestLog(t, home, "-work-a-b/later.jsonl", claudeTestHead(t, "later", "", "/work/x"), claudeTestHead(t, "later", "", "/work/a/b"), claudeTestTotal(t, 30))
	writeClaudeTestLog(t, home, "-work-a-b-c/sub.jsonl", claudeTestHead(t, "sub", "", "/work/a/b/c"))
	writeClaudeTestLog(t, home, "-work-x/elsewhere.jsonl", claudeTestHead(t, "elsewhere", "", "/work/x"))
	writeClaudeTestLog(t, home, "-work-x/elsewhere/subagents/agent-one.jsonl", claudeTestHead(t, "elsewhere", "one", "/work/a/b"))
	writeClaudeTestLog(t, home, "-work-a-b/mislabeled.jsonl", claudeTestHead(t, "ghost", "", "/work/a/b"))
	writeClaudeTestLog(t, home, "-work-a-b/headless.jsonl", summary)
	found := selectClaudeTestFolder(t, home, filepath.FromSlash("/work/a/b")+string(filepath.Separator))
	if want := (FolderSessions{RootIDs: []string{"nested"}, Unidentified: 2}); !reflect.DeepEqual(found, want) {
		t.Fatalf("sessions = %+v, want %+v", found, want)
	}
	wantClaudeTestTree(t, readClaudeTestTree(t, home, "nested"), "nested", 20, false, true)
	wantClaudeTestTree(t, readClaudeTestTree(t, home, "dash"), "dash", 10, false, true)
	if found := selectClaudeTestFolder(t, home, "/work/a-b"); !reflect.DeepEqual(found.RootIDs, []string{"dash"}) {
		t.Fatalf("sessions in /work/a-b = %q", found.RootIDs)
	}
}

func selectClaudeTestFolder(t *testing.T, home, folder string) FolderSessions {
	t.Helper()
	found, err := SelectFolderSessions(SessionProviderClaude, home, folder, allowCodexTestFolder)
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestSelectClaudeFolderSessionsResolveLinks(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "real")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create a link: %v", err)
	}
	home := t.TempDir()
	writeClaudeTestLog(t, home, "-base-link/via-link.jsonl", claudeTestHead(t, "via-link", "", link), claudeTestTotal(t, 10))
	writeClaudeTestLog(t, home, "-base-real/via-real.jsonl", claudeTestHead(t, "via-real", "", target), claudeTestTotal(t, 20))
	writeClaudeTestLog(t, home, "-base-other/other.jsonl", claudeTestHead(t, "other", "", filepath.Join(base, "other")), claudeTestTotal(t, 30))
	for _, folder := range []string{target, link, link + string(filepath.Separator)} {
		if found := selectClaudeTestFolder(t, home, folder); !reflect.DeepEqual(found, FolderSessions{RootIDs: []string{"via-link", "via-real"}}) {
			t.Errorf("sessions in %s = %+v, want via-link and via-real", folder, found)
		}
	}
	if found := selectClaudeTestFolder(t, home, filepath.Join(link, "..", "other")); !reflect.DeepEqual(found.RootIDs, []string{"other"}) {
		t.Errorf("sessions in the deleted folder = %q, want other", found.RootIDs)
	}
}

func TestReadClaudeSessionTreeUsageFailures(t *testing.T) {
	home := t.TempDir()
	writeClaudeTestLog(t, home, "-work-a/root.jsonl", claudeTestHead(t, "root", "", "/work/a"), claudeTestTotal(t, 10))
	writeClaudeTestLog(t, home, "-work-a/root/subagents/agent-stray.jsonl", claudeTestHead(t, "other", "stray", "/work/a"))
	writeClaudeTestLog(t, home, "-work-a/twice.jsonl", claudeTestHead(t, "twice", "", "/work/a"))
	writeClaudeTestLog(t, home, "-work-b/twice.jsonl", claudeTestHead(t, "twice", "", "/work/b"))
	writeClaudeTestLog(t, home, "-factory/factory.jsonl", claudeTestHead(t, "factory", "", "/factory/run"), claudeTestTotal(t, 10))
	writeClaudeTestLog(t, home, "-factory/factory/subagents/agent-fac.jsonl", claudeTestHead(t, "factory", "fac", "/work/a"))
	writeClaudeTestLog(t, home, "-work-c/renamed.jsonl", claudeTestHead(t, "root", "", "/work/c"))
	writeClaudeTestLog(t, home, "-work-d/parent.jsonl", claudeTestHead(t, "parent", "", "/work/d"), claudeTestTotal(t, 10))
	writeClaudeTestLog(t, home, "-work-d/parent/subagents/agent-one.jsonl", claudeTestHead(t, "parent", "two", "/work/d"))
	checkFolder := func(folder string) error {
		if strings.HasPrefix(folder, "/factory/") {
			return errTestFactoryFolder
		}
		return nil
	}
	for _, tc := range []struct {
		id   string
		want error
	}{
		{"missing", ErrSessionLogNotFound},
		{"twice", ErrAmbiguousSession},
		{"renamed", ErrSessionIdentityMismatch},
		{"agent-stray", errClaudeSubagentOwner},
		{"factory", errTestFactoryFolder},
		{"agent-fac", errTestFactoryFolder},
		{"parent", ErrSessionIdentityMismatch},
	} {
		_, err := ReadClaudeSessionTreeUsage(home, tc.id, checkFolder)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.id, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), privateSessionText) {
			t.Errorf("%s: error quotes the log: %v", tc.id, err)
		}
	}
	writeClaudeTestLog(t, home, "-work-e/quiet.jsonl", claudeTestHead(t, "quiet", "", "/work/e"))
	if _, err := ReadClaudeSessionTreeUsage(home, "quiet", checkFolder); !errors.Is(err, ErrNoSessionUsage) {
		t.Errorf("quiet: err = %v, want %v", err, ErrNoSessionUsage)
	}
}
