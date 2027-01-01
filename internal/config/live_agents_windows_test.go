package config

import (
	"strings"
	"testing"
)

func TestLiveAgentsRejectWindowsDriveRelativePrograms(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"coder", `{"repo":"o/r","coder":{"provider":"claude","binary":"C:claude.exe"},"reviewer":"codex"}`, "reload coder"},
		{"reviewer", `{"repo":"o/r","coder":{"provider":"claude","model":"sonnet"},"reviewer":{"provider":"claude","binary":"C:claude.exe"}}`, "reload reviewer"},
	} {
		t.Run("reload "+tc.name, func(t *testing.T) {
			live := NewLiveAgents(loadFromString(t, liveAgentsJSON))
			mustSwitch(t, live, AgentCoder, AgentChange{Model: set("sonnet")})
			before := live.Snapshot()
			_, err := live.Reload(loadFromString(t, tc.raw))
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "absolute path") {
				t.Errorf("Reload error = %v, want %q with a refused relative path", err, tc.want)
			}
			after := live.Snapshot()
			checkRoles(t, after, before.Coder, before.Reviewer)
			if after.Revision != before.Revision {
				t.Errorf("revision = %d, want %d", after.Revision, before.Revision)
			}
		})
	}

	for _, tc := range []struct {
		name string
		raw  string
		role AgentRole
	}{
		{"reviewer borrows the coder program", `{"repo":"o/r","coder":{"provider":"claude","binary":"C:claude.exe"},"reviewer":"codex"}`, AgentReviewer},
		{"coder borrows the reviewer program", `{"repo":"o/r","coder":"codex","reviewer":{"provider":"claude","binary":"C:claude.exe"}}`, AgentCoder},
	} {
		t.Run("switch "+tc.name, func(t *testing.T) {
			live := NewLiveAgents(loadFromString(t, tc.raw))
			before := live.Snapshot()
			_, err := live.Switch(tc.role, AgentChange{Provider: set("claude"), Binary: set("C:claude.exe")})
			if err == nil || !strings.Contains(err.Error(), "absolute path") {
				t.Errorf("Switch error = %v, want a refused relative path", err)
			}
			after := live.Snapshot()
			checkRoles(t, after, before.Coder, before.Reviewer)
			if after.Revision != before.Revision {
				t.Errorf("revision = %d, want %d", after.Revision, before.Revision)
			}
		})
	}
}

func TestLiveAgentsAcceptWindowsProgramNamesAndAbsolutePaths(t *testing.T) {
	for _, binary := range []string{"claude", "claude.exe", `C:\tools\claude.exe`, "C:/tools/claude.exe", `\\server\share\claude.exe`} {
		t.Run(binary, func(t *testing.T) {
			cfg := loadFromString(t, liveAgentsJSON)
			cfg.Coder.Binary = binary
			live := NewLiveAgents(loadFromString(t, liveAgentsJSON))
			update, err := live.Reload(cfg)
			if err != nil {
				t.Fatalf("Reload: %v", err)
			}
			if got := update.After.Coder.Settings.Binary; got != binary {
				t.Errorf("coder binary = %q, want %q", got, binary)
			}
			update = mustSwitch(t, live, AgentReviewer, AgentChange{Provider: set("claude"), Binary: set(binary)})
			if got := update.After.Reviewer.Settings.Binary; got != binary {
				t.Errorf("reviewer binary = %q, want %q", got, binary)
			}
		})
	}
}
