package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestHumanReviewLogins(t *testing.T) {
	many := make([]string, maxHumanReviewLogins+1)
	for i := range many {
		many[i] = strconv.Quote("user" + strconv.Itoa(i))
	}
	for _, tc := range []struct {
		name, json string
		want       []string
		invalid    bool
	}{
		{"omitted", `{}`, nil, false},
		{"empty", `{"human_review_logins":[]}`, []string{}, false},
		{"valid", `{"human_review_logins":["Alice","bob-1"," carol "]}`, []string{"Alice", "bob-1", " carol "}, false},
		{"longest", `{"human_review_logins":["` + strings.Repeat("a", 39) + `"]}`, []string{strings.Repeat("a", 39)}, false},
		{"bot", `{"human_review_logins":["renovate[bot]"]}`, nil, true},
		{"blank", `{"human_review_logins":[" "]}`, nil, true},
		{"leading hyphen", `{"human_review_logins":["-alice"]}`, nil, true},
		{"double hyphen", `{"human_review_logins":["a--b"]}`, nil, true},
		{"too long", `{"human_review_logins":["` + strings.Repeat("a", 40) + `"]}`, nil, true},
		{"underscore", `{"human_review_logins":["a_b"]}`, nil, true},
		{"too many", `{"human_review_logins":[` + strings.Join(many, ",") + `]}`, nil, true},
		{"not a list", `{"human_review_logins":"alice"}`, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(tc.json), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if tc.invalid {
				if cfg != nil || err == nil || !strings.Contains(err.Error(), "human_review_logins") {
					t.Fatalf("invalid logins loaded as %+v, error %v", cfg, err)
				}
				return
			}
			if err != nil || cfg == nil || !reflect.DeepEqual(cfg.HumanReviewLogins, tc.want) {
				t.Fatalf("loaded %+v, error %v, want %q", cfg, err, tc.want)
			}
		})
	}
}

func TestHumanReviewLoginsOmittedWhenSaved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := Save(path, &Config{Repo: "o/r"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "human_review_logins") {
		t.Fatalf("saved config = %s, %v", data, err)
	}
	if err := Save(path, &Config{Repo: "o/r", HumanReviewLogins: []string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil || len(cfg.HumanReviewLogins) != 1 || cfg.HumanReviewLogins[0] != "alice" {
		t.Fatalf("round trip = %+v, %v", cfg, err)
	}
}
