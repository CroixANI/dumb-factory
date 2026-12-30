package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"dumb-factory/internal/config"
)

func repositoryCheckLogs(t *testing.T, cfg *config.Config) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	logRepositoryChecks(slog.New(slog.NewJSONHandler(&out, nil)), cfg)
	var entries []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		delete(entry, "time")
		entries = append(entries, entry)
	}
	return entries
}

func TestLogRepositoryChecksWithoutChecks(t *testing.T) {
	want := []map[string]any{{"level": "WARN", "msg": "no repository checks declared; the Claude coder has no build commands"}}
	for _, repository := range []*config.RepositoryConfig{nil, {SetupCommands: [][]string{{"npm", "ci"}}}} {
		if got := repositoryCheckLogs(t, &config.Config{Repository: repository}); !reflect.DeepEqual(got, want) {
			t.Errorf("repository %+v: log entries = %v, want %v", repository, got, want)
		}
	}
}

func TestLogRepositoryChecksWithChecks(t *testing.T) {
	cfg := &config.Config{Repository: &config.RepositoryConfig{Checks: []config.Check{
		{Name: "test", Run: []string{"npm", "test"}},
		{Name: "lint", Run: []string{"npm", "run", "lint"}},
	}}}
	want := []map[string]any{{"level": "INFO", "msg": "repository checks declared",
		"checks": []any{"test", "lint"}, "coder_programs": []any{"npm"}}}
	if got := repositoryCheckLogs(t, cfg); !reflect.DeepEqual(got, want) {
		t.Errorf("log entries = %v, want %v", got, want)
	}
}
