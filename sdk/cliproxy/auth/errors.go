package auth

import "errors"

const connectionLifecycleErrorCode = "connection_lifecycle"

// ErrorCodeStreamTruncated identifies an accepted generation whose stream ended
// early. It must not cool a credential or cause another generation to be submitted.
const ErrorCodeStreamTruncated = "stream_truncated"

// ErrorCodeZeroOutput identifies an abnormal upstream completion that produced
// no usable output. It can fail over, but must not cool the credential.
const ErrorCodeZeroOutput = "zero_output"

func isStreamTruncatedError(err error) bool {
	var truncated interface{ IsStreamTruncated() bool }
	if errors.As(err, &truncated) && truncated.IsStreamTruncated() {
		return true
	}
	var authErr *Error
	return errors.As(err, &authErr) && authErr != nil && authErr.Code == ErrorCodeStreamTruncated
}

const (
	ErrorCodeRequestScoped = "request_scoped"
	ErrorCodeForceCooldown = "force_cooldown"
)

// Error describes an authentication related failure in a provider agnostic format.
type Error struct {
	// Code is a short machine readable identifier.
	Code string `json:"code,omitempty"`
	// Message is a human readable description of the failure.
	Message string `json:"message"`
	// Retryable indicates whether a retry might fix the issue automatically.
	Retryable bool `json:"retryable"`
	// HTTPStatus optionally records an HTTP-like status code for the error.
	HTTPStatus int `json:"http_status,omitempty"`
}

// Error implements the error interface.
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

// StatusCode implements optional status accessor for manager decision making.
func (e *Error) StatusCode() int {
	if e == nil {
		return 0
	}
	return e.HTTPStatus
}

func isSessionAffinityBoundError(err error) bool {
	var authErr *Error
	if !errors.As(err, &authErr) || authErr == nil {
		return false
	}
	switch authErr.Code {
	case "session_auth_retry", "session_auth_unavailable":
		return true
	default:
		return false
	}
}
