package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCoderTimeout(t *testing.T) {
	for _, tc := range []struct {
		name, json string
		want       time.Duration
	}{
		{"omitted", `{}`, 30 * time.Minute},
		{"zero", `{"coder_timeout":0}`, 30 * time.Minute},
		{"minimum", `{"coder_timeout":1}`, time.Minute},
		{"custom", `{"coder_timeout":60}`, time.Hour},
		{"maximum", `{"coder_timeout":1440}`, 24 * time.Hour},
		{"negative", `{"coder_timeout":-1}`, 0},
		{"above maximum", `{"coder_timeout":1441}`, 0},
		{"fraction", `{"coder_timeout":1.5}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(tc.json), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if tc.want == 0 {
				if cfg != nil || err == nil || !strings.Contains(err.Error(), "coder_timeout") {
					t.Fatalf("invalid timeout loaded as %+v, error %v", cfg, err)
				}
				return
			}
			if err != nil || cfg == nil || cfg.EffectiveCoderTimeout() != tc.want {
				t.Fatalf("loaded %+v, error %v, want timeout %s", cfg, err, tc.want)
			}
		})
	}
}
