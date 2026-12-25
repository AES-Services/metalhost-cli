package command

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"connectrpc.com/connect"
)

func TestHandleErrorMapsConnectCodes(t *testing.T) {
	cases := []struct {
		code     connect.Code
		wantExit int
		wantText string
	}{
		{connect.CodeUnauthenticated, 4, "auth login"},
		{connect.CodePermissionDenied, 3, "permission"},
		{connect.CodeNotFound, 5, "not found"},
		{connect.CodeUnavailable, 6, "could not be reached"},
		{connect.CodeAlreadyExists, 9, "already exists"},
		{connect.CodeInvalidArgument, 2, "rejected"},
	}
	for _, tc := range cases {
		var buf bytes.Buffer
		err := connect.NewError(tc.code, fmt.Errorf("boom"))
		got := HandleError(&buf, err)
		if got != tc.wantExit {
			t.Fatalf("%s: exit = %d, want %d", tc.code, got, tc.wantExit)
		}
		if !strings.Contains(strings.ToLower(buf.String()), tc.wantText) {
			t.Fatalf("%s: output %q missing %q", tc.code, buf.String(), tc.wantText)
		}
	}
}

func TestHandleErrorPlainError(t *testing.T) {
	var buf bytes.Buffer
	if got := HandleError(&buf, errors.New("nope")); got != 1 {
		t.Fatalf("exit = %d, want 1", got)
	}
	if !strings.Contains(buf.String(), "nope") {
		t.Fatalf("output = %q", buf.String())
	}
}

func TestHandleErrorNil(t *testing.T) {
	var buf bytes.Buffer
	if got := HandleError(&buf, nil); got != 0 {
		t.Fatalf("exit = %d, want 0", got)
	}
}

func TestHandleErrorOfACommandThatKnowsBetter(t *testing.T) {
	cause := connect.NewError(connect.CodeUnavailable, errors.New("busy"))
	cause.Meta().Set("X-Request-Id", "req-1")
	var buf bytes.Buffer
	if got := HandleError(&buf, fmt.Errorf("wrapped: %w", &exitError{code: 6, message: "look first", cause: cause})); got != 6 {
		t.Fatalf("exit = %d, want 6", got)
	}
	// The general advice for an unavailable server is to check the endpoint and try again.
	if !strings.Contains(buf.String(), "Error: look first") || strings.Contains(buf.String(), "could not be reached") {
		t.Fatalf("output = %q", buf.String())
	}
	buf.Reset()
	if got := HandleError(&buf, refuse("no %s", "way")); got != 2 || buf.String() != "Error: no way\n" {
		t.Fatalf("exit = %d, output = %q", got, buf.String())
	}
}

// Only a refusal is certain to have changed nothing.
func TestOutcomeUnknown(t *testing.T) {
	for code, want := range map[connect.Code]bool{
		connect.CodeInvalidArgument: false, connect.CodeFailedPrecondition: false, connect.CodeAborted: false,
		connect.CodeAlreadyExists: false, connect.CodePermissionDenied: false, connect.CodeResourceExhausted: false,
		connect.CodeInternal: true, connect.CodeUnavailable: true, connect.CodeDeadlineExceeded: true, connect.CodeUnknown: true, connect.CodeCanceled: true,
	} {
		if got := outcomeUnknown(connect.NewError(code, errors.New("x"))); got != want {
			t.Errorf("%s: %v, want %v", code, got, want)
		}
	}
	if !outcomeUnknown(errors.New("connection reset")) {
		t.Error("a broken connection is not a refusal")
	}
}

func TestHintsOfBareMetalSales(t *testing.T) {
	for reason, want := range map[string]string{
		"OFFER_CHANGED":              "metalhost baremetal preview",
		"SOLD_OUT":                   "metalhost baremetal catalog list",
		"TERMS_NOT_ACCEPTED":         "--accept-terms",
		"AUTO_TOP_UP_REQUIRED":       "`metalhost wallet auto-recharge configure WALLET --enabled --threshold-minor CENTS --amount-minor CENTS --payment-method payment-methods/ID`",
		"QUOTE_EXPIRED":              "metalhost baremetal orders list",
		"COMMITMENT_ACTIVE":          "metalhost baremetal contract end NAME",
		"REMAINDER_NOT_ACKNOWLEDGED": "Nothing was ended",
	} {
		var buf bytes.Buffer
		err := &reasonedError{err: connect.NewError(connect.CodeFailedPrecondition, errors.New("refused")), info: errorInfo{Reason: reason}}
		if code := HandleError(&buf, err); code != 2 || !strings.Contains(buf.String(), want) || !strings.Contains(buf.String(), "("+reason+")") {
			t.Errorf("%s: exit %d, output %q, want %q", reason, code, buf.String(), want)
		}
	}
}
