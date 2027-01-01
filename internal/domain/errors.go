package domain

import (
	"errors"
)

type ErrorType int

const (
	ErrorTypeRetryable ErrorType = iota
	ErrorTypePermanent
)

type LogError struct {
	Type    ErrorType
	Message string
	Code    int
}

func (e *LogError) Error() string {
	return e.Message
}

func IsRetryable(err error) bool {
	// nil is neither permanent nor retryable, callers should check for nil first.
	if err == nil {
		return false
	}
	var domainErr *LogError
	ok := errors.As(err, &domainErr)
	if !ok {
		return true
	}

	return domainErr.Type == ErrorTypeRetryable
}
