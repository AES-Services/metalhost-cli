package command

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"
)

// readiness is how far a new resource is.
type readiness struct {
	name, state string
	reason      string // why it failed, when the API says it
}

// writeWhenReady prints the answer of a create that names no operation. With --wait it first asks
// for the resource until it can be used, and fails when it cannot: such a create is answered while
// the resource is still being made. what names the resource, and check is the command that shows it.
func (c *commandContext) writeWhenReady(cmd *cobra.Command, answer proto.Message, now readiness, what, check string, read func(ctx context.Context, name string) (proto.Message, readiness, error)) error {
	if !c.root.wait {
		return c.write(answer)
	}
	name := now.name
	check = fmt.Sprintf("metalhost %s %s", check, name)
	var deadline time.Time
	if c.root.waitTimeout > 0 {
		deadline = time.Now().Add(c.root.waitTimeout)
	}
	silent := false
	for {
		switch now.state {
		case "READY", "AVAILABLE", "ATTACHED":
			return c.write(answer)
		case "ERROR", "FAILED", "DELETING", "DELETED":
			if err := c.write(answer); err != nil {
				return err
			}
			message := fmt.Sprintf("%s %s cannot be used: its state is %s", what, name, now.state)
			if now.reason != "" {
				message += " (" + now.reason + ")"
			}
			return &exitError{code: exitGeneric, message: message}
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			if err := c.write(answer); err != nil {
				return err
			}
			return &exitError{code: exitGeneric, message: fmt.Sprintf(
				"timed out after %s: %s %s was created and is still %s.\nCheck it with `%s`.", c.root.waitTimeout, what, name, now.state, check)}
		}
		select {
		case <-cmd.Context().Done():
			return cmd.Context().Err()
		case <-time.After(waitPoll):
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), waitRetry)
		next, state, err := read(ctx, name)
		cancel()
		if err == nil {
			answer, now, silent = next, state, false
			continue
		}
		if !worthAsking(err) || cmd.Context().Err() != nil {
			return &exitError{code: exitCodeFor(connect.CodeOf(err)), cause: err, message: fmt.Sprintf(
				"%s %s was created, but its state could not be read (%s).\nCheck it with `%s`.", what, name, errorText(err), check)}
		}
		if !silent {
			silent = true
			fmt.Fprintf(c.root.errOut(), "The API does not answer (%s). Still waiting for %s.\n", errorText(err), name)
		}
	}
}
