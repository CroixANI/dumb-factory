package store

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/runner"
)

const editResult = `{"files":["main.go"],"status":"success","prUrl":null,"branch":"work/issue-1","prTitle":null,"prBody":null,"summary":"done"}`

func openEditAttempt(t *testing.T, root string) (*Attempt, runner.SubmissionEndpoint) {
	t.Helper()
	scope := AttemptScope{Repository: "owner/repo", Issue: 1, Run: "run", Role: "coder", Edit: true}
	a := newTestAttempt(t, root, scope)
	endpoint, err := OpenSubmissionEndpoint(a.Dir(), a.ID(), scope)
	if err != nil {
		t.Fatal(err)
	}
	return a, endpoint
}

func TestEditAttemptResult(t *testing.T) {
	a, endpoint := openEditAttempt(t, attemptRoot(t))
	if endpoint.Name() != "submit_result" || endpoint.SubmissionTool != runner.EditSubmissionTool() {
		t.Fatal("wrong edit submission tool")
	}
	if err := endpoint.Submit([]byte(editResult)); err != nil {
		t.Fatal(err)
	}
	got, err := a.Consume()
	if err != nil || got.Review != nil || got.Coder == nil || got.Coder.Status != "success" ||
		got.Coder.Branch == nil || *got.Coder.Branch != "work/issue-1" || !slices.Equal(got.Coder.Files, []string{"main.go"}) {
		t.Fatalf("unexpected edit result %+v, %v", got.Coder, err)
	}
	if _, err := a.Consume(); err == nil {
		t.Fatal("consumed edits twice")
	}
}

func TestEditAttemptFailedResult(t *testing.T) {
	a, endpoint := openEditAttempt(t, attemptRoot(t))
	raw := `{"files":[],"status":"failed","prUrl":null,"branch":null,"prTitle":null,"prBody":null,"summary":"could not finish"}`
	if err := endpoint.Submit([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	got, err := a.Consume()
	if err != nil || got.Coder == nil || got.Coder.Status != "failed" || got.Coder.Summary != "could not finish" || len(got.Coder.Files) != 0 {
		t.Fatalf("unexpected failed result %+v, %v", got.Coder, err)
	}
}

func TestEditAttemptScope(t *testing.T) {
	root := attemptRoot(t)
	a, _ := openEditAttempt(t, root)
	scope := AttemptScope{Repository: "owner/repo", Issue: 1, Run: "run", Role: "coder"}
	if _, err := OpenSubmissionEndpoint(a.Dir(), a.ID(), scope); err == nil {
		t.Fatal("opened edit attempt with legacy schema")
	}
	scope = reviewScope()
	scope.Edit = true
	if _, err := NewAttempt(root, scope); err == nil {
		t.Fatal("allocated coder edit tool for a reviewer")
	}
}

func TestEditAttemptRejectsInvalidSchema(t *testing.T) {
	for name, raw := range map[string]string{
		"incomplete":                strings.Replace(editResult, `"prTitle":null,`, "", 1),
		"missing files":             strings.Replace(editResult, `"files":["main.go"],`, "", 1),
		"wrong item type":           strings.Replace(editResult, `"main.go"`, "null", 1),
		"wrong files type":          strings.Replace(editResult, `["main.go"]`, "null", 1),
		"unknown field":             strings.Replace(editResult, `"files"`, `"attempt":"other","files"`, 1),
		"duplicate field":           strings.Replace(editResult, `"files"`, `"files":[],"files"`, 1),
		"published PR":              strings.Replace(editResult, `"prUrl":null`, `"prUrl":"url"`, 1),
		"success with null branch":  strings.Replace(editResult, `"work/issue-1"`, "null", 1),
		"success with empty branch": strings.Replace(editResult, `"work/issue-1"`, `""`, 1),
		"success without files":     strings.Replace(editResult, `["main.go"]`, "[]", 1),
		"failure with files":        strings.Replace(editResult, `"success"`, `"failed"`, 1),
		"empty file path":           strings.Replace(editResult, `"main.go"`, `""`, 1),
		"review":                    string(attemptApproval("ok")),
	} {
		t.Run(name, func(t *testing.T) {
			a, endpoint := openEditAttempt(t, attemptRoot(t))
			if err := endpoint.Submit([]byte(raw)); err == nil {
				t.Fatal("accepted invalid edit result")
			}
			if err := endpoint.Submit([]byte(editResult)); err == nil {
				t.Fatal("invalid turn accepted a replacement")
			}
			if got, err := a.Consume(); err == nil || got.Coder != nil {
				t.Fatal("consumed invalid edit attempt")
			}
		})
	}
}

func TestEditAttemptMissing(t *testing.T) {
	root := attemptRoot(t)
	a, _ := openEditAttempt(t, root)
	if got, err := a.Consume(); !errors.Is(err, os.ErrNotExist) || got.Coder != nil {
		t.Fatalf("expected missing result, got %+v, %v", got, err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("expected an empty attempt root after consumption, got %v, %v", entries, err)
	}
}

func TestEditAttemptDuplicate(t *testing.T) {
	root := attemptRoot(t)
	a, first := openEditAttempt(t, root)
	scope := AttemptScope{Repository: "owner/repo", Issue: 1, Run: "run", Role: "coder", Edit: true}
	second, err := OpenSubmissionEndpoint(a.Dir(), a.ID(), scope)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Submit([]byte(editResult)); err != nil {
		t.Fatal(err)
	}
	if err := second.Submit([]byte(editResult)); !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected duplicate result, got %v", err)
	}
	if got, err := a.Consume(); err == nil || got.Coder != nil {
		t.Fatal("released edits after duplicate submission")
	}
}

func TestEditAttemptStale(t *testing.T) {
	root := attemptRoot(t)
	old, endpoint := openEditAttempt(t, root)
	retry, _ := openEditAttempt(t, root)
	if err := endpoint.Submit([]byte(editResult)); err != nil {
		t.Fatal(err)
	}
	record, err := os.ReadFile(filepath.Join(old.Dir(), attemptResult))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(retry.Dir(), attemptResult), record, FilePerm); err != nil {
		t.Fatal(err)
	}
	if got, err := retry.Consume(); err == nil || got.Coder != nil {
		t.Fatal("consumed edits from a different attempt")
	}
}

func TestEditAttemptLate(t *testing.T) {
	for _, finish := range []string{"complete", "cancel after submission", "cancel before submission"} {
		t.Run(finish, func(t *testing.T) {
			root := attemptRoot(t)
			old, endpoint := openEditAttempt(t, root)
			if finish != "cancel before submission" {
				if err := endpoint.Submit([]byte(editResult)); err != nil {
					t.Fatal(err)
				}
			}
			if finish == "complete" {
				if _, err := old.Consume(); err != nil {
					t.Fatal(err)
				}
			} else if err := old.Cleanup(); err != nil {
				t.Fatal(err)
			}
			retry, next := openEditAttempt(t, root)
			if err := endpoint.Submit([]byte(editResult)); err == nil {
				t.Fatal("closed edit endpoint accepted a late result")
			}
			if _, err := old.CheckPublished(); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("closed edit result survived: %v", err)
			}
			if err := next.Submit([]byte(editResult)); err != nil {
				t.Fatal(err)
			}
			if _, err := retry.Consume(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
