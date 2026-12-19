package runner

import "errors"

// NotStartedError reports that a harness call failed before its process
// existed (the executable is missing or cannot be run): the operating system
// refused to start it, so nothing of the call ever ran or wrote anywhere. It is
// the runner's explicit evidence for a caller that must otherwise treat every
// failure as one that may have left a child writing in the working directory.
// A failure that is not proven to be this one (a canceled or timed out call, a
// process that started and failed, an invocation that could not be built)
// never carries it.
type NotStartedError struct{ Err error }

// Error returns the message of the cause.
func (e *NotStartedError) Error() string { return e.Err.Error() }

// Unwrap returns the cause.
func (e *NotStartedError) Unwrap() error { return e.Err }

// IsNotStarted reports whether err proves that the harness process was never
// started.
func IsNotStarted(err error) bool {
	var ns *NotStartedError
	return errors.As(err, &ns)
}
