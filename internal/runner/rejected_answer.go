package runner

import "errors"

type RejectedAnswerError struct{ Err error }

func (e *RejectedAnswerError) Error() string { return e.Err.Error() }

func (e *RejectedAnswerError) Unwrap() error { return e.Err }

func IsRejectedAnswer(err error) bool {
	var rejected *RejectedAnswerError
	return errors.As(err, &rejected)
}

type reportedFailureError struct{ error }
