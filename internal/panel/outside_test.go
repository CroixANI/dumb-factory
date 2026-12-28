package panel

import (
	"testing"

	"dumb-factory/internal/store"
)

func TestOutsideWorkNamesEveryKind(t *testing.T) {
	for kind, want := range map[string]OutsideWork{
		store.KindArchive: {Label: "Release archive", Noun: "release archive"},
		store.KindIssue:   {Label: "PR repair", Noun: "PR repair"},
		store.KindResume:  {Label: "PR repair", Noun: "PR repair"},
		"":                {Label: "Other work", Noun: "other work"},
	} {
		if got := NewOutsideWork(kind); got != want {
			t.Errorf("outside work %q = %+v, want %+v", kind, got, want)
		}
	}
}
