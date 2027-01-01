package main

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

//go:embed testdata/release-triggers.golden
var releaseTriggers string

var githubContextPath = regexp.MustCompile(`^github\.[a-z_]+(?:\.[a-z_]+)*$`)

func loadWorkflow(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n")
}

func loadReleaseWorkflow(t *testing.T) string {
	t.Helper()
	return loadWorkflow(t, "release.yml")
}

func topLevelKey(line string) (string, bool) {
	if line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '#' {
		return "", false
	}
	key, _, ok := strings.Cut(line, ":")
	return key, ok
}

func topLevelKeys(workflow string) []string {
	var keys []string
	for _, line := range strings.Split(workflow, "\n") {
		if key, ok := topLevelKey(line); ok {
			keys = append(keys, key)
		}
	}
	return keys
}

func workflowRunName(workflow string) (string, error) {
	for _, line := range strings.Split(workflow, "\n") {
		key, ok := topLevelKey(line)
		if !ok {
			continue
		}
		switch key {
		case "jobs":
			return "", errors.New("run-name must precede jobs")
		case "run-name":
			_, value, _ := strings.Cut(line, ":")
			return unquoteScalar(strings.TrimSpace(value))
		}
	}
	return "", errors.New("run-name is missing")
}

func unquoteScalar(value string) (string, error) {
	switch {
	case strings.HasPrefix(value, `"`):
		return strconv.Unquote(value)
	case strings.HasPrefix(value, "'"):
		if len(value) < 2 || !strings.HasSuffix(value, "'") {
			return "", fmt.Errorf("unterminated scalar %q", value)
		}
		return strings.ReplaceAll(value[1:len(value)-1], "''", "'"), nil
	case value == "":
		return "", errors.New("run-name is empty")
	}
	return value, nil
}

func renderRunName(template string, github map[string]string) (string, error) {
	var out strings.Builder
	rest := template
	for {
		before, after, found := strings.Cut(rest, "${{")
		out.WriteString(before)
		if !found {
			return out.String(), nil
		}
		expression, remainder, closed := strings.Cut(after, "}}")
		if !closed {
			return "", fmt.Errorf("unclosed expression in %q", template)
		}
		value, err := evaluateFallback(expression, github)
		if err != nil {
			return "", err
		}
		out.WriteString(value)
		rest = remainder
	}
}

func evaluateFallback(expression string, github map[string]string) (string, error) {
	for _, operand := range strings.Split(expression, "||") {
		path := strings.TrimSpace(operand)
		if !githubContextPath.MatchString(path) {
			return "", fmt.Errorf("operand %q is unavailable before jobs start", path)
		}
		if value := github[strings.TrimPrefix(path, "github.")]; value != "" {
			return value, nil
		}
	}
	return "", nil
}

func milestoneEvent(title, openIssues string) map[string]string {
	return map[string]string{
		"event_name": "milestone", "ref": "refs/heads/main", "ref_name": "main",
		"event.milestone.title": title, "event.milestone.open_issues": openIssues,
	}
}

func tagPush(tag string) map[string]string {
	return map[string]string{"event_name": "push", "ref": "refs/tags/" + tag, "ref_name": tag}
}

func TestReleaseRunNameIdentifiesAttempts(t *testing.T) {
	template, err := workflowRunName(loadReleaseWorkflow(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name   string
		github map[string]string
		want   string
	}{
		{"milestone with open issues fails in prepare", milestoneEvent("release/0.0.10 Factory Panel", "2"), "Release | release/0.0.10 Factory Panel"},
		{"milestone with invalid version fails in prepare", milestoneEvent("release/next Factory Panel", "0"), "Release | release/next Factory Panel"},
		{"closed release milestone", milestoneEvent("release/0.0.10", "0"), "Release | release/0.0.10"},
		{"skipped non-release milestone", milestoneEvent("Backlog", "0"), "Release | Backlog"},
		{"tag retry", tagPush("release/0.0.10"), "Release | release/0.0.10"},
		{"prerelease tag", tagPush("release/0.1.0-rc.1"), "Release | release/0.1.0-rc.1"},
		{"invalid tag fails in prepare", tagPush("release/v1"), "Release | release/v1"},
	} {
		got, err := renderRunName(template, tt.github)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if got != tt.want {
			t.Errorf("%s: run-name = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestReleaseRunNamePrecedesJobs(t *testing.T) {
	keys := topLevelKeys(loadReleaseWorkflow(t))
	want := []string{"name", "run-name", "on", "permissions", "jobs"}
	if !slices.Equal(keys, want) {
		t.Errorf("top-level keys = %q, want %q", keys, want)
	}
}

func TestReleaseTriggersAndPermissionsPreserved(t *testing.T) {
	workflow := loadReleaseWorkflow(t)
	_, afterOn, found := strings.Cut(workflow, "\non:\n")
	if !found {
		t.Fatal("release workflow has no on block")
	}
	section, _, found := strings.Cut(afterOn, "\njobs:\n")
	if !found {
		t.Fatal("release workflow has no jobs block")
	}
	if got := "on:\n" + strings.TrimRight(section, "\n") + "\n"; got != releaseTriggers {
		t.Errorf("triggers and permissions = %q, want %q", got, releaseTriggers)
	}
}

func TestReleasePublicationChecksPreserved(t *testing.T) {
	workflow := loadReleaseWorkflow(t)
	for _, check := range []string{
		"if: (github.event_name == 'push' && !github.event.deleted) || startsWith(github.event.milestone.title, 'release/')",
		`if [ "$MILESTONE_OPEN_ISSUES" != "0" ]; then`,
		`read -r tag _ <<< "$MILESTONE_TITLE"`,
		`if [[ "$tag" != release/* ]]; then`,
		`if ! [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then`,
		"uses: ./.github/workflows/ci.yml",
		"full: true",
		"needs: [prepare, verify]",
		"group: publish-${{ needs.prepare.outputs.tag }}",
		"cancel-in-progress: false",
		"contents: write",
		"ref: ${{ github.sha }}",
		`run: CGO_ENABLED=0 go build -o "$RUNNER_TEMP/release-publisher" ./scripts/release`,
		`run: '"$RUNNER_TEMP/release-publisher"'`,
	} {
		if !strings.Contains(workflow, check) {
			t.Errorf("release workflow lost publication check %q", check)
		}
	}
}

func TestTagTokenReachesOnlyThePublicationStep(t *testing.T) {
	before, step, found := strings.Cut(loadReleaseWorkflow(t), "      - name: Publish or resume the verified release\n")
	if !found {
		t.Fatal("release workflow has no publication step")
	}
	want := []string{
		"env:",
		"TAG: ${{ needs.prepare.outputs.tag }}",
		"GH_REPO: ${{ github.repository }}",
		"GH_TOKEN: ${{ github.token }}",
		"RELEASE_TAG_TOKEN: ${{ secrets.RELEASE_TAG_TOKEN }}",
		`run: '"$RUNNER_TEMP/release-publisher"'`,
	}
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(step), "\n") {
		got = append(got, strings.TrimSpace(line))
	}
	if !slices.Equal(got, want) {
		t.Errorf("publication step = %q, want %q", got, want)
	}
	const build = "      - name: Build the release publisher\n" +
		`        run: CGO_ENABLED=0 go build -o "$RUNNER_TEMP/release-publisher" ./scripts/release` + "\n"
	if !strings.HasSuffix(before, build) {
		t.Errorf("the step before publication does not only build the publisher: %q", before[strings.LastIndex(before, "      - name:"):])
	}
	if strings.Contains(before, "secrets") || strings.Contains(before, tagTokenName) {
		t.Error("the workflow uses a secret outside the publication step")
	}
}

func TestReleaseRunNameRejectsUnavailableNames(t *testing.T) {
	for _, tt := range []struct {
		name     string
		workflow string
	}{
		{"missing", "name: Release\non:\n  push:\njobs:\n  prepare:\n"},
		{"after jobs", "name: Release\njobs:\n  prepare:\nrun-name: Release | ${{ github.ref_name }}\n"},
		{"job level only", "name: Release\njobs:\n  prepare:\n    run-name: Release\n"},
		{"empty", "name: Release\nrun-name:\njobs:\n"},
		{"unterminated quote", "name: Release\nrun-name: 'Release | x\njobs:\n"},
		{"job output", "name: Release\nrun-name: \"Release | ${{ needs.prepare.outputs.tag }}\"\njobs:\n"},
		{"step output", "name: Release\nrun-name: Release | ${{ steps.meta.outputs.tag || github.ref_name }}\njobs:\n"},
		{"unclosed expression", "name: Release\nrun-name: Release | ${{ github.ref_name\njobs:\n"},
	} {
		template, err := workflowRunName(tt.workflow)
		if err == nil {
			_, err = renderRunName(template, tagPush("release/0.0.10"))
		}
		if err == nil {
			t.Errorf("%s: run-name %q was accepted", tt.name, template)
		}
	}
}

func TestReleaseRunNameRendersSingleQuotedScalars(t *testing.T) {
	template, err := workflowRunName("run-name: 'Release ''${{ github.ref_name }}'''\njobs:\n")
	if err != nil {
		t.Fatal(err)
	}
	got, err := renderRunName(template, tagPush("release/0.0.10"))
	if err != nil || got != "Release 'release/0.0.10'" {
		t.Errorf("run-name = %q, %v", got, err)
	}
}
