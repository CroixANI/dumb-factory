package runner

import "errors"

type NotStartedError struct{ Err error }

func (e *NotStartedError) Error() string { return e.Err.Error() }

func (e *NotStartedError) Unwrap() error { return e.Err }

func IsNotStarted(err error) bool {
	var ns *NotStartedError
	return errors.As(err, &ns)
}
