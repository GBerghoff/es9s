package exitcode

import (
	"errors"
	"fmt"
	"testing"
)

func TestCodedErrorAndNew(t *testing.T) {
	cause := errors.New("dial tcp timeout")
	ce := New(Connection, "GET /_cluster/health failed", cause)
	if ce.Code != Connection {
		t.Fatalf("Code = %d, want %d", ce.Code, Connection)
	}
	if ce.Message != "GET /_cluster/health failed" {
		t.Fatalf("Message = %q", ce.Message)
	}
	if ce.Err != cause {
		t.Fatalf("Err = %v, want %v", ce.Err, cause)
	}
	if want := "GET /_cluster/health failed: dial tcp timeout"; ce.Error() != want {
		t.Fatalf("Error() = %q, want %q", ce.Error(), want)
	}
	if !errors.Is(ce, cause) {
		t.Fatal("expected errors.Is(ce, cause) to be true")
	}
	if ce.Unwrap() != cause {
		t.Fatalf("Unwrap() = %v, want %v", ce.Unwrap(), cause)
	}
}

func TestCodedErrorFormatting(t *testing.T) {
	var nilErr *CodedError
	if nilErr.Error() != "" {
		t.Fatalf("nil Error() = %q, want empty", nilErr.Error())
	}
	if nilErr.Unwrap() != nil {
		t.Fatalf("nil Unwrap() = %v, want nil", nilErr.Unwrap())
	}

	msgOnly := New(BadRequest, "bad flag", nil)
	if msgOnly.Error() != "bad flag" {
		t.Fatalf("msgOnly.Error() = %q", msgOnly.Error())
	}
	if msgOnly.Unwrap() != nil {
		t.Fatalf("msgOnly.Unwrap() = %v, want nil", msgOnly.Unwrap())
	}

	causeOnly := New(Critical, "", errors.New("cluster red"))
	if causeOnly.Error() != "cluster red" {
		t.Fatalf("causeOnly.Error() = %q", causeOnly.Error())
	}

	empty := New(Warning, "", nil)
	if empty.Error() != "" {
		t.Fatalf("empty.Error() = %q, want empty", empty.Error())
	}
}

func TestCodeOf(t *testing.T) {
	if got := CodeOf(nil); got != OK {
		t.Fatalf("CodeOf(nil) = %d, want %d", got, OK)
	}

	if got := CodeOf(errors.New("plain error")); got != Warning {
		t.Fatalf("CodeOf(plain) = %d, want %d", got, Warning)
	}

	coded := New(Auth, "unauthorized", nil)
	if got := CodeOf(coded); got != Auth {
		t.Fatalf("CodeOf(coded) = %d, want %d", got, Auth)
	}

	wrapped := fmt.Errorf("outer context: %w", coded)
	if got := CodeOf(wrapped); got != Auth {
		t.Fatalf("CodeOf(wrapped) = %d, want %d", got, Auth)
	}

	var typedNil *CodedError
	var errIface error = typedNil
	if got := CodeOf(errIface); got != Warning {
		t.Fatalf("CodeOf(typedNil) = %d, want %d", got, Warning)
	}
}
