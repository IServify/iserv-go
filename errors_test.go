package iserv_test

import (
	"errors"
	"io"
	"testing"

	"github.com/IServify/iserv-go"
)

func TestErrorUnwrapAndErrorCode(t *testing.T) {
	t.Parallel()

	err := &iserv.Error{
		Err:        iserv.ErrUnauthorized,
		Cause:      io.ErrUnexpectedEOF,
		Op:         "email.list",
		Code:       "session_expired",
		Message:    "session expired",
		StatusCode: 401,
		Details:    map[string]string{"url": "/iserv/mail"},
	}

	if !errors.Is(err, iserv.ErrUnauthorized) {
		t.Error("expected errors.Is(err, ErrUnauthorized) to be true")
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Error("expected errors.Is(err, io.ErrUnexpectedEOF) to be true")
	}
	if got := iserv.ErrorCode(err); got != "session_expired" {
		t.Errorf("ErrorCode = %q, want %q", got, "session_expired")
	}
	if got := err.Error(); got != "email.list: session expired" {
		t.Errorf("Error() = %q", got)
	}

	sdkErr, ok := errors.AsType[*iserv.Error](err)
	if !ok || sdkErr.StatusCode != 401 {
		t.Fatalf("errors.AsType[*iserv.Error] failed: %v, %v", sdkErr, ok)
	}

	var nilErr *iserv.Error
	if nilErr.Error() != "" || nilErr.Unwrap() != nil {
		t.Error("nil *Error methods should return zero values")
	}
	if iserv.ErrorCode(errors.New("plain error")) != "" {
		t.Error("ErrorCode on non-SDK error should be empty")
	}
}
