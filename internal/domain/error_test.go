package domain

import (
	"errors"
	"fmt"
	"testing"
)

func TestIsRetryable(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		isRetryable bool
	}{
		{
			name:        "retryable_simple",
			err:         &LogError{Type: ErrorTypeRetryable},
			isRetryable: true,
		},
		{
			name:        "permanent_simple",
			err:         &LogError{Type: ErrorTypePermanent},
			isRetryable: false,
		},
		{
			name:        "retryable_wrapped",
			err:         fmt.Errorf("error: %w", &LogError{Type: ErrorTypeRetryable}),
			isRetryable: true,
		},
		{
			name:        "permanent_wrapped",
			err:         fmt.Errorf("error: %w", &LogError{Type: ErrorTypePermanent}),
			isRetryable: false,
		},
		{
			name:        "plain_error",
			err:         errors.New("error"),
			isRetryable: true,
		},
		{
			name:        "nil",
			err:         nil,
			isRetryable: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			isRetryable := IsRetryable(test.err)

			if isRetryable != test.isRetryable {
				t.Errorf("IsRetryable(): %v, expected: %v", isRetryable, test.isRetryable)
			}
		})
	}
}
