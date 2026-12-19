package main

import (
	"testing"

	"dumb-factory/internal/factory"
	"dumb-factory/internal/release"
)

func TestReleaseIdleResultMapsBothFlags(t *testing.T) {
	for _, in := range []release.IdleResult{
		{}, {Changed: true}, {Failed: true}, {Changed: true, Failed: true},
	} {
		if got, want := releaseIdleResult(in), (factory.IdleResult{Changed: in.Changed, Failed: in.Failed}); got != want {
			t.Errorf("releaseIdleResult(%+v) = %+v, want %+v", in, got, want)
		}
	}
}
