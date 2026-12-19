package main

import (
	"testing"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/factory"
)

func TestWorkResultMapsEveryDeliveryResult(t *testing.T) {
	for _, tc := range []struct {
		in   delivery.Result
		want factory.WorkResult
	}{
		{delivery.ResultMerged, factory.WorkMerged},
		{delivery.ResultHandoff, factory.WorkHandoff},
		{delivery.ResultEscalated, factory.WorkEscalated},
		{delivery.ResultFailed, factory.WorkFailed},
		{delivery.ResultCanceled, factory.WorkCanceled},
		{delivery.Result(-1), factory.WorkFailed},
		{delivery.Result(99), factory.WorkFailed},
	} {
		if got := workResult(tc.in); got != tc.want {
			t.Errorf("workResult(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestIdleResultMapsBothFlags(t *testing.T) {
	for _, in := range []delivery.IdleResult{
		{}, {Changed: true}, {Failed: true}, {Changed: true, Failed: true},
	} {
		if got, want := idleResult(in), (factory.IdleResult{Changed: in.Changed, Failed: in.Failed}); got != want {
			t.Errorf("idleResult(%+v) = %+v, want %+v", in, got, want)
		}
	}
}
