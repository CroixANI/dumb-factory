package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestVerificationCanceled(t *testing.T) {
	mismatch := errors.New("repository mismatch")
	for _, tc := range []struct {
		name      string
		err       error
		parentErr error
		want      bool
	}{
		{"signal cancellation", fmt.Errorf("verify: %w", context.Canceled), context.Canceled, true},
		{"independent cancellation", context.Canceled, nil, false},
		{"mismatch before signal", mismatch, context.Canceled, false},
		{"deadline before signal", context.DeadlineExceeded, context.Canceled, false},
		{"parent deadline", context.Canceled, context.DeadlineExceeded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := verificationCanceled(tc.err, tc.parentErr); got != tc.want {
				t.Fatalf("verificationCanceled(%v, %v) = %v, want %v", tc.err, tc.parentErr, got, tc.want)
			}
		})
	}
}
