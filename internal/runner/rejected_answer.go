package runner

import "errors"

const maxRejectedAnswerLogSize = 1024

type RejectedAnswerError struct{ Err error }

func (e *RejectedAnswerError) Error() string {
	return truncate(e.Err.Error(), maxRejectedAnswerLogSize)
}

func (e *RejectedAnswerError) Unwrap() error { return e.Err }

func IsRejectedAnswer(err error) bool {
	var rejected *RejectedAnswerError
	return errors.As(err, &rejected)
}

type reportedFailureError struct{ error }
