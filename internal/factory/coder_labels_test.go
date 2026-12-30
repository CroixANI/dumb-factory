package factory

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"dumb-factory/internal/github"
)

func TestSelectIssuesSkipsInvalidCoderLabelsAndKeepsDispatching(t *testing.T) {
	src := &fakeSource{issues: []github.Issue{
		labeled(1, "", "model:mystery"),
		labeled(2, ""),
		labeled(3, "", "effort:low"),
	}}
	var checked []int
	check := func(issue github.Issue) error {
		checked = append(checked, issue.Number)
		if issue.HasLabel("model:mystery") {
			return errors.New(`issue #1: coder model label: unknown value "mystery"`)
		}
		return nil
	}
	var logs bytes.Buffer
	opts := SelectOptions{CoderLabels: check, Logger: slog.New(slog.NewTextHandler(&logs, nil))}

	got, err := SelectIssues(context.Background(), src, opts, 2)
	if err != nil {
		t.Fatal(err)
	}
	if nums := issueNumbers(got); !reflect.DeepEqual(nums, []int{2, 3}) {
		t.Fatalf("selected = %v, want the other eligible issues", nums)
	}
	if !reflect.DeepEqual(checked, []int{1, 2, 3}) {
		t.Fatalf("checked = %v", checked)
	}
	for _, want := range []string{"skipping issue with invalid coder labels", "issue=1", "coder model label", "mystery"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %q:\n%s", want, logs.String())
		}
	}

	src.issues[0] = labeled(1, "", "model:haiku")
	got, err = SelectIssues(context.Background(), src, opts, 3)
	if err != nil {
		t.Fatal(err)
	}
	if nums := issueNumbers(got); !reflect.DeepEqual(nums, []int{1, 2, 3}) {
		t.Fatalf("selected after correction = %v, want the corrected issue too", nums)
	}
}

func TestSelectIssuesChecksCoderLabelsOnlyForOtherwiseEligibleIssues(t *testing.T) {
	src := &fakeSource{
		issues: []github.Issue{
			labeled(1, "", "type:feature", "model:mystery"),
			labeled(2, "Blocked by #3", "model:mystery"),
			labeled(3, ""),
		},
		blockers: bodyBlockers,
	}
	var checked []int
	opts := SelectOptions{Logger: quietLogger(), CoderLabels: func(issue github.Issue) error {
		checked = append(checked, issue.Number)
		return nil
	}}
	got, err := SelectIssues(context.Background(), src, opts, 3)
	if err != nil {
		t.Fatal(err)
	}
	if nums := issueNumbers(got); !reflect.DeepEqual(nums, []int{3}) || !reflect.DeepEqual(checked, []int{3}) {
		t.Fatalf("selected = %v, checked = %v", nums, checked)
	}
}
