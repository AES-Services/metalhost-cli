package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"connectrpc.com/connect"
)

// Exit codes. 1 is the catch-all; the rest let scripts branch on failure class
// (e.g. retry on 6/unavailable, re-auth on 4/unauthenticated).
const (
	exitGeneric       = 1
	exitInvalid       = 2
	exitPermission    = 3
	exitUnauthacted   = 4
	exitNotFound      = 5
	exitUnavailable   = 6
	exitAlreadyExists = 9
	exitInterrupted   = 130
)

// exitError is a failure that says itself what to do next, with its own exit code. It is for the
// cases where the general advice for the cause would be wrong: a request refused before anything
// was sent, or one whose outcome is unknown and must not simply be sent again.
type exitError struct {
	code    int
	message string
	cause   error
}

// errNoKey is the answer to a command that needs a person who is signed in.
var errNoKey = &exitError{code: exitUnauthacted, message: "you are not signed in. Run `metalhost auth login`, or set METALHOST_API_KEY"}

func (e *exitError) Error() string { return e.message }
func (e *exitError) Unwrap() error { return e.cause }

// refuse stops a command the CLI will not send as it was typed (exit 2, nothing was requested).
func refuse(format string, args ...any) error {
	return &exitError{code: exitInvalid, message: fmt.Sprintf(format, args...)}
}

// outcomeUnknown reports whether a change may have been made although the call failed. Only a
// refusal is certain: the server gives it before it changes anything. A lost answer, a timeout and
// an internal error can all come after the change was stored.
func outcomeUnknown(err error) bool {
	var ce *connect.Error
	if !errors.As(err, &ce) {
		return true
	}
	switch ce.Code() {
	case connect.CodeInvalidArgument, connect.CodeFailedPrecondition, connect.CodeOutOfRange,
		connect.CodeNotFound, connect.CodeAlreadyExists, connect.CodeAborted,
		connect.CodePermissionDenied, connect.CodeUnauthenticated,
		connect.CodeResourceExhausted, connect.CodeUnimplemented:
		return false
	default:
		return true
	}
}

// HandleError renders err to w in a human-friendly way and returns the process
// exit code. It unwraps connect errors to show the status + message + an
// actionable hint instead of the raw "unauthenticated: ..." string, and maps
// the connect code to a stable exit code for scripting.
func HandleError(w io.Writer, err error) int {
	if err == nil {
		return 0
	}
	var exit *exitError
	if errors.As(err, &exit) {
		fmt.Fprintf(w, "Error: %s\n", exit.message)
		if info, ok := errorInfoOf(exit.cause); ok && info.RequestID != "" {
			fmt.Fprintf(w, "  Request ID: %s (include it if you contact support)\n", info.RequestID)
		}
		return exit.code
	}
	if errors.Is(err, context.Canceled) {
		fmt.Fprintln(w, "Aborted.")
		return exitInterrupted
	}

	var connectErr *connect.Error
	if !errors.As(err, &connectErr) {
		fmt.Fprintf(w, "Error: %s\n", err.Error())
		// The answers of cobra itself to a word it does not know, and to missing or clashing flags.
		for _, usage := range []string{"unknown command ", "required flag(s) ", "if any flags in the group "} {
			if strings.HasPrefix(err.Error(), usage) {
				return exitInvalid
			}
		}
		return exitGeneric
	}

	code := connectErr.Code()
	info, hasInfo := errorInfoOf(err)
	label := code.String()
	if hasInfo && info.Reason != "" {
		label = info.Reason
	}
	fmt.Fprintf(w, "Error: %s (%s)\n", connectErr.Message(), label)
	if hint := hintForReason(info.Reason); hint != "" {
		fmt.Fprintf(w, "  %s\n", hint)
	} else if hint := hintForCode(code); hint != "" {
		fmt.Fprintf(w, "  %s\n", hint)
	}
	if hasInfo && info.RequestID != "" {
		fmt.Fprintf(w, "  Request ID: %s (include it if you contact support)\n", info.RequestID)
	}
	return exitCodeFor(code)
}

// hintForReason gives the next step for reasons more specific than their code.
func hintForReason(reason string) string {
	switch reason {
	case "BILLING_INSUFFICIENT_BALANCE":
		return "Add funds to the wallet (see `metalhost wallet`), then retry."
	case "QUOTA_EXCEEDED":
		return "A quota limit was reached — check `metalhost quota list` or request an increase with `metalhost quota request`."
	case "TRUST_TIER_LIMIT":
		return "New accounts are limited until the first top-up settles — add funds to raise the limit."
	case "CAPACITY_UNAVAILABLE":
		return "Not enough capacity right now — try a smaller size or another datacenter, or open a ticket with `metalhost support ticket create`."
	case "RATE_LIMITED":
		return "Too many requests — wait a moment and retry."
	case "OFFER_CHANGED":
		return "The price or delivery changed since it was shown. Nothing was ordered; look at the new offer with `metalhost baremetal preview`, then order again."
	case "SOLD_OUT":
		return "Look for another server with `metalhost baremetal catalog list`."
	case "TERMS_NOT_ACCEPTED":
		return "Read the service terms that `metalhost baremetal preview` shows, then order again with --accept-terms VERSION."
	case "AUTO_TOP_UP_REQUIRED":
		return "Turn on automatic top-up with `metalhost wallet auto-recharge configure WALLET --enabled --threshold-minor CENTS --amount-minor CENTS --payment-method payment-methods/ID`."
	case "QUOTE_EXPIRED":
		return "See what was ordered with `metalhost baremetal orders list`, and the current price with `metalhost baremetal preview`."
	case "COMMITMENT_ACTIVE":
		return "See the contract with `metalhost baremetal contract get NAME`. End it with `metalhost baremetal contract end NAME`."
	case "REMAINDER_NOT_ACKNOWLEDGED":
		return "The amount owed changed since it was shown. Nothing was ended; run the command again to see the new amount."
	case "INTERNAL", "DATACENTER_UNREACHABLE":
		return "This is a server-side failure — retry, or open a ticket with `metalhost support ticket create`."
	default:
		return ""
	}
}

func hintForCode(code connect.Code) string {
	switch code {
	case connect.CodeUnauthenticated:
		return "Not signed in, or the password or API key is wrong. Sign in with `metalhost auth login`, or set METALHOST_API_KEY."
	case connect.CodePermissionDenied:
		return "Your principal lacks permission for this action — check the org/project role with `metalhost iam members list`."
	case connect.CodeNotFound:
		return "Resource not found — confirm the name (try the matching `list` command)."
	case connect.CodeUnavailable, connect.CodeDeadlineExceeded:
		return "The API could not be reached. Check your network and --endpoint. If the command changes something, look whether it went through before you run it again."
	case connect.CodeAlreadyExists:
		return "A resource with that name already exists."
	case connect.CodeInvalidArgument, connect.CodeFailedPrecondition:
		return "The request was rejected — re-check the flags and resource state."
	default:
		return ""
	}
}

func exitCodeFor(code connect.Code) int {
	switch code {
	case connect.CodeInvalidArgument, connect.CodeFailedPrecondition, connect.CodeOutOfRange:
		return exitInvalid
	case connect.CodePermissionDenied:
		return exitPermission
	case connect.CodeUnauthenticated:
		return exitUnauthacted
	case connect.CodeNotFound:
		return exitNotFound
	case connect.CodeUnavailable, connect.CodeDeadlineExceeded:
		return exitUnavailable
	case connect.CodeAlreadyExists:
		return exitAlreadyExists
	default:
		return exitGeneric
	}
}
