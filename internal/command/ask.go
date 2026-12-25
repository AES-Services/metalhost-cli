package command

import (
	"fmt"

	"github.com/spf13/cobra"
)

// alwaysAsks marks a command that runs for another one, which has asked from the start.
const alwaysAsks = "always-asks"

// askAtTerminal is for a change that takes money or cannot be undone, in a command that was
// released without a question. notice says what is about to happen, with the amount, and is always
// printed on stderr. At a terminal the person is asked as well, unless --yes answered it. Without a
// terminal nobody can answer, and the scripts that run the command were written when it did not ask,
// so it goes on. Commands that have asked from the start use confirm.
func askAtTerminal(cmd *cobra.Command, yes bool, notice, question string) error {
	if notice != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), notice)
	}
	if yes || !stdinIsTerminal(cmd) && cmd.Annotations[alwaysAsks] == "" {
		return nil
	}
	return confirm(cmd, false, question)
}

// retryKey is the idempotency key of one request that must not be made twice: the given one, or a
// new one. A new one is said before the request leaves, because a process killed while it waits says
// nothing more. what names the request, as in "retry this renewal".
func retryKey(cmd *cobra.Command, given, what string) string {
	if given != "" {
		return given
	}
	key := newRequestID()
	fmt.Fprintf(cmd.ErrOrStderr(), "Idempotency key %s (pass --idempotency-key %s to retry this %s).\n", key, key, what)
	return key
}

// renewalKey is the key of the renewal of a term that ends at termEnd. While a renewal has not gone
// through, that end stays the same, so a script that repeats a failed one does not pay twice.
func renewalKey(cmd *cobra.Command, given string, termEnd int64) string {
	if given != "" || termEnd == 0 {
		return retryKey(cmd, given, "renewal")
	}
	key := fmt.Sprintf("term-ending-%d", termEnd)
	fmt.Fprintf(cmd.ErrOrStderr(), "Idempotency key %s (pass --idempotency-key %s to retry this renewal).\n", key, key)
	return key
}

// unknownWithKey is err, or when the change may have been made anyway, how to find out without
// making it twice. change completes "we do not know whether …".
func unknownWithKey(err error, change, key string) error {
	if err == nil || !outcomeUnknown(err) {
		return err
	}
	return &exitError{code: exitUnavailable, cause: err, message: fmt.Sprintf(
		"we do not know whether %s (%s).\nRun the same command again with --idempotency-key %s. It is not done twice.", change, errorText(err), key)}
}
