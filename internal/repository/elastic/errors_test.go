package elastic

import (
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/anuraghagawane/luma/internal/domain"
	"github.com/elastic/go-elasticsearch/v9/typedapi/types"
)

func TestClassifyStatus(t *testing.T) {
	tests := []struct {
		name         string
		code         int
		expectedType domain.ErrorType
	}{
		{
			name:         "bad_request",
			code:         http.StatusBadRequest,
			expectedType: domain.ErrorTypePermanent,
		},
		{
			name:         "not_found",
			code:         http.StatusNotFound,
			expectedType: domain.ErrorTypePermanent,
		},
		{
			name:         "conflict",
			code:         http.StatusConflict,
			expectedType: domain.ErrorTypePermanent,
		},
		{
			name:         "too_many_request",
			code:         http.StatusTooManyRequests,
			expectedType: domain.ErrorTypeRetryable,
		},
		{
			name:         "internal_error",
			code:         http.StatusInternalServerError,
			expectedType: domain.ErrorTypeRetryable,
		},
		{
			name:         "bad_gateway",
			code:         http.StatusBadGateway,
			expectedType: domain.ErrorTypeRetryable,
		},
		{
			name:         "service_unavailable",
			code:         http.StatusServiceUnavailable,
			expectedType: domain.ErrorTypeRetryable,
		},
		{
			name:         "unknown_code",
			code:         0,
			expectedType: domain.ErrorTypeRetryable,
		},
		{
			name:         "found",
			code:         http.StatusFound,
			expectedType: domain.ErrorTypeRetryable,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			errType := classifyStatus(test.code)
			if errType != test.expectedType {
				t.Errorf("classifyStatus() = %v, expected: %v", errType, test.expectedType)
			}
		})
	}
}

func TestItemError(t *testing.T) {
	tests := []struct {
		name                string
		inputItem           *types.ResponseItem
		expectErr           bool
		expectType          domain.ErrorType
		expectCode          int
		expectMessageType   bool
		expectMessageReason bool
		expectGenericErr    bool
	}{
		{
			name: "ok",
			inputItem: &types.ResponseItem{
				Status: 200,
				Error:  nil,
			},
			expectErr: false,
		},
		{
			name: "accepted",
			inputItem: &types.ResponseItem{
				Status: 201,
				Error:  nil,
			},
			expectErr: false,
		},
		{
			name: "bad_request",
			inputItem: &types.ResponseItem{
				Status: 400,
				Error: &types.ErrorCause{
					Type:   "internal",
					Reason: new("bad_request"),
				},
			},
			expectErr:           true,
			expectType:          domain.ErrorTypePermanent,
			expectCode:          http.StatusBadRequest,
			expectMessageType:   true,
			expectMessageReason: true,
		},
		{
			name: "too_many_request",
			inputItem: &types.ResponseItem{
				Status: 429,
				Error: &types.ErrorCause{
					Type:   "too_many_request",
					Reason: new("many request exception"),
				},
			},
			expectErr:           true,
			expectType:          domain.ErrorTypeRetryable,
			expectCode:          http.StatusTooManyRequests,
			expectMessageType:   true,
			expectMessageReason: true,
		},
		{
			name: "service_unavailable",
			inputItem: &types.ResponseItem{
				Status: 503,
				Error: &types.ErrorCause{
					Type:   "service_unavailable",
					Reason: new("service_unavailable"),
				},
			},
			expectErr:           true,
			expectType:          domain.ErrorTypeRetryable,
			expectCode:          http.StatusServiceUnavailable,
			expectMessageType:   true,
			expectMessageReason: true,
		},
		{
			name: "bad_request_without_error",
			inputItem: &types.ResponseItem{
				Status: 400,
				Error:  nil,
			},
			expectErr:           true,
			expectType:          domain.ErrorTypePermanent,
			expectCode:          http.StatusBadRequest,
			expectMessageType:   false,
			expectMessageReason: false,
			expectGenericErr:    true,
		},
		{
			name: "bad_request_without_reason",
			inputItem: &types.ResponseItem{
				Status: 400,
				Error: &types.ErrorCause{
					Type: "internal",
				},
			},
			expectErr:           true,
			expectType:          domain.ErrorTypePermanent,
			expectCode:          http.StatusBadRequest,
			expectMessageType:   true,
			expectMessageReason: false,
			expectGenericErr:    false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := itemError(*test.inputItem)
			if test.expectErr != (err != nil) {
				t.Fatalf("Error Expected: %t, got: %t", test.expectErr, err != nil)
			}

			if err == nil {
				return
			}

			var itemErr *domain.LogError
			if !errors.As(err, &itemErr) {
				t.Fatalf("itemError() returned %T, want *domain.LogError", err)
			}

			if itemErr.Type != test.expectType {
				t.Fatalf("Type: %v, want: %v", itemErr.Type, test.expectType)
			}

			if itemErr.Code != test.expectCode {
				t.Fatalf("Code: %d, want: %d", itemErr.Code, test.expectCode)
			}

			if test.expectMessageType && !strings.Contains(itemErr.Message, test.inputItem.Error.Type) {
				t.Fatalf("Expected Message Type %v in %v", test.inputItem.Error.Type, itemErr.Message)
			}

			if test.expectMessageReason && !strings.Contains(itemErr.Message, *test.inputItem.Error.Reason) {
				t.Fatalf("Expected Message Reason %v in %v", test.inputItem.Error.Reason, itemErr.Message)
			}

			if test.expectGenericErr && !strings.Contains(itemErr.Message, "status "+strconv.Itoa(test.expectCode)) {
				t.Fatalf("Expected Message %v in %v", itemErr.Message, "status "+strconv.Itoa(test.expectCode))
			}
		})
	}
}

func TestConvertESErrorToDomain(t *testing.T) {
	tests := []struct {
		name              string
		err               error
		expectedErrorType domain.ErrorType
		expectedCode      int
	}{
		{
			name: "elastic_bad_request",
			err: &types.ElasticsearchError{
				Status: http.StatusBadRequest,
			},
			expectedErrorType: domain.ErrorTypePermanent,
			expectedCode:      http.StatusBadRequest,
		},
		{
			name: "elastic_service_unavailable",
			err: &types.ElasticsearchError{
				Status: http.StatusServiceUnavailable,
			},
			expectedErrorType: domain.ErrorTypeRetryable,
			expectedCode:      http.StatusServiceUnavailable,
		},
		{
			name:              "network error",
			err:               &net.DNSError{IsTimeout: true},
			expectedErrorType: domain.ErrorTypeRetryable,
		},
		{
			name:              "unknown error",
			err:               errors.New("unknown error"),
			expectedErrorType: domain.ErrorTypeRetryable,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := convertESErrorToDomain(test.err)
			if err == nil {
				t.Fatalf("Expected err got nil")
			}

			var domainErr *domain.LogError

			if !errors.As(err, &domainErr) {
				t.Fatalf("Expected a LogError got: %v", err)
			}

			if test.expectedCode != 0 && domainErr.Code != test.expectedCode {
				t.Fatalf("Expected Code: %d, got %d", test.expectedCode, domainErr.Code)
			}

			if domainErr.Type != test.expectedErrorType {
				t.Fatalf("Expected Type: %v, got %v", test.expectedErrorType, domainErr.Type)
			}
		})
	}
}

func TestValidateForIndex(t *testing.T) {
	tests := []struct {
		name      string
		document  domain.Log
		expectErr bool
	}{
		{
			name: "valid",
			document: domain.Log{
				EventID: "abc-1",
			},
			expectErr: false,
		},
		{
			name: "len_512",
			document: domain.Log{
				EventID: strings.Repeat("s", 512),
			},
			expectErr: false,
		},
		{
			name: "exceed_512",
			document: domain.Log{
				EventID: strings.Repeat("s", 513),
			},
			expectErr: true,
		},
		{
			name: "multibyte_len_512",
			document: domain.Log{
				EventID: strings.Repeat("é", 256),
			},
			expectErr: false,
		},
		{
			name: "multibyte_exceed_512",
			document: domain.Log{
				EventID: strings.Repeat("é", 257),
			},
			expectErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateForIndex(test.document)
			if test.expectErr != (err != nil) {
				t.Errorf("validateForIndex(%d-byte id) error = %v, want error: %t", len(test.document.EventID), err, test.expectErr)
				return
			}

			if err == nil {
				return
			}

			var domainErr *domain.LogError
			if !errors.As(err, &domainErr) {
				t.Errorf("Expected: domainLogError, got: %v", err)
			}

			if domain.IsRetryable(err) {
				t.Errorf("Expected: permanent error, got retryable, error: %v", err)
			}
		})
	}
}
