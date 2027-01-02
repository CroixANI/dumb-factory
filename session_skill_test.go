package main

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/store"
)

const recordSessionSkillPath = ".agents/skills/record-session/SKILL.md"

type skillTableRow struct{ key, text string }

func readRecordSessionSkill(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(recordSessionSkillPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func skillSection(t *testing.T, skill, heading string) string {
	t.Helper()
	_, rest, ok := strings.Cut(skill, "\n## "+heading+"\n")
	if !ok {
		t.Fatalf("skill has no section %q", heading)
	}
	section, _, _ := strings.Cut(rest, "\n## ")
	return section
}

func skillTable(t *testing.T, skill, heading string) []skillTableRow {
	t.Helper()
	var rows []skillTableRow
	for _, line := range strings.Split(skillSection(t, skill, heading), "\n") {
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		if len(cells) != 2 {
			continue
		}
		key := strings.TrimSpace(cells[0])
		if !strings.HasPrefix(key, "`") || !strings.HasSuffix(key, "`") {
			continue
		}
		rows = append(rows, skillTableRow{strings.Trim(key, "`"), strings.TrimSpace(cells[1])})
	}
	return rows
}

func skillCommands(t *testing.T, skill string) [][]string {
	t.Helper()
	var commands [][]string
	fenced := false
	for _, line := range strings.Split(skill, "\n") {
		text := strings.TrimSpace(line)
		if strings.HasPrefix(text, "```") {
			fenced = !fenced
			continue
		}
		if !fenced || text == "" {
			continue
		}
		args, err := splitSkillCommand(text)
		if err != nil {
			t.Fatalf("command %q: %v", text, err)
		}
		if len(args) < 3 || args[0] != "dumb-factory" || args[1] != sessionCommand || args[2] != sessionRecordCommand {
			t.Fatalf("code block holds %q, want only dumb-factory %s commands", text, sessionUsage)
		}
		commands = append(commands, args[2:])
	}
	if fenced {
		t.Fatal("skill has an unterminated code block")
	}
	return commands
}

func splitSkillCommand(line string) ([]string, error) {
	var args []string
	var current []rune
	quoted, started := false, false
	for _, r := range line {
		switch {
		case r == '"':
			quoted, started = !quoted, true
		case r == ' ' && !quoted:
			if started {
				args = append(args, string(current))
				current, started = nil, false
			}
		default:
			current, started = append(current, r), true
		}
	}
	if quoted {
		return nil, errors.New("unterminated quote")
	}
	if started {
		args = append(args, string(current))
	}
	return args, nil
}

func substituteSkillPlaceholder(args []string, placeholder, value string) []string {
	out := slices.Clone(args)
	for i, arg := range out {
		if arg == placeholder {
			out[i] = value
		}
	}
	return out
}

func TestSplitSkillCommand(t *testing.T) {
	got, err := splitSkillCommand(`dumb-factory session record --task ""  --task "release 0.0.13"`)
	want := []string{"dumb-factory", "session", "record", "--task", "", "--task", "release 0.0.13"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("splitSkillCommand = %q, %v, want %q", got, err, want)
	}
	if _, err := splitSkillCommand(`--task "open`); err == nil {
		t.Fatal("splitSkillCommand accepted an unterminated quote")
	}
}

func TestRecordSessionSkillCommandsParse(t *testing.T) {
	commands := skillCommands(t, readRecordSessionSkill(t))
	if len(commands) < 5 {
		t.Fatalf("skill holds %d commands, want the current session, both worktrees and the orchestrator", len(commands))
	}
	var calls []sessionRecordCall
	for _, command := range commands {
		for provider := range sessionProviders {
			for _, category := range store.SessionCategories() {
				args := substituteSkillPlaceholder(substituteSkillPlaceholder(command, "<provider>", provider), "<category>", category)
				var stderr bytes.Buffer
				call, code, ok := parseSessionRecord(args, &stderr)
				if !ok || code != exitOK || stderr.Len() > 0 {
					t.Fatalf("%q: ok = %v, exit = %d, stderr = %s", args, ok, code, &stderr)
				}
				if call.provider != provider {
					t.Fatalf("%q: provider = %q, want the placeholder %q", args, call.provider, provider)
				}
				if slices.Contains(command, "<category>") && call.category != category {
					t.Fatalf("%q: category = %q, want the placeholder %q", args, call.category, category)
				}
				calls = append(calls, call)
			}
		}
	}
	for _, want := range []struct {
		category  string
		folder    bool
		minTasks  int
		mustExist string
	}{
		{"coding", true, 1, "author worktree"},
		{"review", true, 1, "reviewer worktree"},
		{"orchestration", false, 2, "orchestrator with the labels of all tasks"},
	} {
		if !slices.ContainsFunc(calls, func(c sessionRecordCall) bool {
			return c.category == want.category && (c.folder != "") == want.folder && len(c.tasks) >= want.minTasks
		}) {
			t.Errorf("skill has no command for the %s", want.mustExist)
		}
	}
	if !slices.ContainsFunc(calls, func(c sessionRecordCall) bool { return c.folder == "" && !c.setTasks }) {
		t.Error("skill has no command for the current session without labels")
	}
}

func TestRecordSessionSkillMatchesCLI(t *testing.T) {
	skill := readRecordSessionSkill(t)
	if !strings.HasPrefix(skill, "---\nname: record-session\n") {
		t.Fatal("skill front matter does not name record-session")
	}
	var categories []string
	for _, row := range skillTable(t, skill, "Category") {
		categories = append(categories, row.key)
	}
	if want := store.SessionCategories(); !slices.Equal(categories, want) {
		t.Errorf("skill categories = %q, want %q", categories, want)
	}
	var providers []string
	for _, row := range skillTable(t, skill, "Provider") {
		providers = append(providers, row.key)
		if provider, ok := sessionProviders[row.key]; ok && row.text != provider.harness {
			t.Errorf("skill names provider %s %q, want %q", row.key, row.text, provider.harness)
		}
	}
	want := make([]string, 0, len(sessionProviders))
	for provider := range sessionProviders {
		want = append(want, provider)
	}
	slices.Sort(want)
	if !slices.Equal(providers, want) {
		t.Errorf("skill providers = %q, want %q", providers, want)
	}
}

func TestRecordSessionSkillCoversSafeUse(t *testing.T) {
	skill := readRecordSessionSkill(t)
	for _, want := range []string{
		"Never read the logs, estimate, add up or convert usage yourself",
		"Never bypass the sandbox",
		"tool-setup.md#sandbox-permissions",
		"Record after the work is finished",
		"Keep the author and each reviewer in separate worktrees",
		"Wait until the thread has finished",
		"Pass the labels of all tasks that you served so far",
		"Never pass `--cwd` for the shared checkout of a project",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("skill lacks %q", want)
		}
	}
}
