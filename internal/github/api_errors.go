package github

import (
	"context"
	"errors"
	"strings"
)

var (
	ErrForbidden   = errors.New("GitHub access denied")
	ErrNotFound    = errors.New("GitHub resource not found")
	ErrRateLimited = errors.New("GitHub rate limit reached")
)

type apiError struct {
	kind error
	err  error
}

func (e *apiError) Error() string { return e.err.Error() }

func (e *apiError) Unwrap() []error { return []error{e.kind, e.err} }

func classifyAPIError(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if kind := apiErrorKind(strings.ToLower(err.Error())); kind != nil {
		return &apiError{kind: kind, err: err}
	}
	return err
}

func apiErrorKind(msg string) error {
	switch {
	case strings.Contains(msg, "(http 429)"),
		strings.Contains(msg, "(http 403)") && strings.Contains(msg, "rate limit"),
		strings.Contains(msg, "api rate limit exceeded"),
		strings.Contains(msg, "secondary rate limit"):
		return ErrRateLimited
	case strings.Contains(msg, "(http 401)"), strings.Contains(msg, "(http 403)"):
		return ErrForbidden
	case strings.Contains(msg, "(http 404)"):
		return ErrNotFound
	}
	return nil
}
