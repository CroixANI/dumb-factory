package main

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestSplitCoversEveryListedNameOnce(t *testing.T) {
	for _, count := range []int{4, 5, 6, 7, 939} {
		var listing strings.Builder
		var want []string
		for i := 0; i < count; i++ {
			name := fmt.Sprintf("Test%d", i)
			want = append(want, name)
			fmt.Fprintln(&listing, name)
		}
		listing.WriteString("ok  \tsample/heavy\t0.005s\n")
		names, err := parseListing(listing.String())
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(names, want) {
			t.Fatalf("%d tests: parsed names differ from the listing", count)
		}
		const total = 4
		shards := split(names, total)
		if len(shards) != total {
			t.Fatalf("%d tests: got %d shards, want %d", count, len(shards), total)
		}
		selected := make(map[string]int)
		for i, shard := range shards {
			if len(shard) < count/total || len(shard) > count/total+1 {
				t.Errorf("%d tests: shard %d has %d names", count, i+1, len(shard))
			}
			pattern := regexp.MustCompile(runPattern(shard))
			for _, name := range want {
				if pattern.MatchString(name) {
					selected[name]++
				}
			}
		}
		for _, name := range want {
			if selected[name] != 1 {
				t.Errorf("%d tests: %s is selected by %d shards, want 1", count, name, selected[name])
			}
		}
	}
}

func TestParseListing(t *testing.T) {
	const summary = "ok  \tsample/heavy\t0.005s\n"
	for _, tt := range []struct {
		name, listing string
		want          []string
	}{
		{"kinds", "TestA\nBenchmarkA\nFuzzA\nExample\nExampleA_b\nTestÜ1\n" + summary, []string{"TestA", "FuzzA", "Example", "ExampleA_b", "TestÜ1"}},
		{"name in two test packages", "TestA\nTestB\nTestA\n" + summary, []string{"TestA", "TestB"}},
		{"line endings", "TestA\r\n" + strings.ReplaceAll(summary, "\n", "\r\n"), []string{"TestA"}},
		{"empty", "", nil},
		{"no summary", "TestA\n", nil},
		{"no tests", summary, nil},
		{"only benchmarks", "BenchmarkA\n" + summary, nil},
		{"no test files", "?   \tsample/heavy\t[no test files]\n", nil},
		{"unknown line", "TestA\nwarning: something\n" + summary, nil},
		{"two packages", "TestA\n" + summary + "TestB\n" + summary, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseListing(tt.listing)
			if (err == nil) != (tt.want != nil) || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("names = %q, %v, want %q", got, err, tt.want)
			}
		})
	}
}

func TestParseShard(t *testing.T) {
	index, total, err := parseShard("2/4")
	if index != 2 || total != 4 || err != nil {
		t.Errorf("2/4 = %d, %d, %v", index, total, err)
	}
	for _, value := range []string{"", "1", "/", "1/", "/4", "0/4", "5/4", "-1/4", "1/0", "a/4", "1/4/4"} {
		if _, _, err := parseShard(value); err == nil {
			t.Errorf("%q was accepted", value)
		}
	}
}
