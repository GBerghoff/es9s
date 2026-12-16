// Package exitcode defines semantic CLI exit codes and coded errors.
package exitcode

import (
	"errors"
	"fmt"
)

const (
	// OK indicates a healthy cluster or successful read/write operation.
	OK = 0
	// Warning indicates a yellow cluster or non-critical warnings.
	Warning = 1
	// Critical indicates a red cluster, critical diagnosis, or HTTP 5xx response.
	Critical = 2
	// Connection indicates a network, timeout, or TLS handshake error.
	Connection = 3
	// Auth indicates an HTTP 401 or 403 authentication/authorization failure.
	Auth = 4
	// BadRequest indicates invalid input, HTTP 4xx errors, blocked writes, or missing TTY.
	BadRequest = 5
)

// CodedError carries a semantic exit code alongside a human-readable message.
type CodedError struct {
	Code    int
	Message string
	Err     error
}

// Error implements the error interface.
func (e *CodedError) Error() string {
	if e == nil {
		return ""
	}
	switch {
	case e.Message != "" && e.Err != nil:
		return fmt.Sprintf("%s: %v", e.Message, e.Err)
	case e.Message != "":
		return e.Message
	case e.Err != nil:
		return e.Err.Error()
	default:
		return "unknown error"
	}
}

// Unwrap returns the underlying error for errors.Is / errors.As.
func (e *CodedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// New constructs a CodedError with the provided exit code, message, and cause.
func New(code int, msg string, err error) *CodedError {
	return &CodedError{
		Code:    code,
		Message: msg,
		Err:     err,
	}
}

// CodeOf extracts the semantic exit code from err, returning OK for nil
// and 1 for non-coded errors.
func CodeOf(err error) int {
	if err == nil {
		return OK
	}
	var ce *CodedError
	if errors.As(err, &ce) {
		return ce.Code
	}
	return Warning
}
