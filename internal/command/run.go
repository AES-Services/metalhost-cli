package command

import (
	"context"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	opsv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/ops/v1"
)

// unaryMethod is the shape of every generated connect unary client method, e.g.
// ComputeServiceClient.ListVirtualMachines. Capturing it lets the helpers below
// drive any RPC generically.
type unaryMethod[Req, Resp any] func(context.Context, *connect.Request[Req]) (*connect.Response[Resp], error)

// invoke runs a unary RPC and returns the response message type-erased as a
// proto.Message (every connect response message is one).
func invoke[Req, Resp any](cmd *cobra.Command, method unaryMethod[Req, Resp], req *Req) (proto.Message, error) {
	resp, err := method(cmd.Context(), connect.NewRequest(req))
	if err != nil {
		return nil, err
	}
	return any(resp.Msg).(proto.Message), nil
}

// invokeList runs a list RPC, optionally following next_page_token to merge all
// pages into the first response (clearing the token so output looks complete).
func invokeList[Req, Resp any](cmd *cobra.Command, method unaryMethod[Req, Resp], req *Req, all bool) (proto.Message, error) {
	first, err := method(cmd.Context(), connect.NewRequest(req))
	if err != nil {
		return nil, err
	}
	acc := any(first.Msg).(proto.Message)
	if all {
		reqMsg := any(req).(proto.Message)
		for token := nextPageToken(acc); token != ""; {
			if !setPageToken(reqMsg, token) {
				break
			}
			next, err := method(cmd.Context(), connect.NewRequest(req))
			if err != nil {
				return nil, err
			}
			appendListItems(acc, any(next.Msg).(proto.Message))
			if nextPageToken(any(next.Msg).(proto.Message)) == token {
				break
			}
			token = nextPageToken(any(next.Msg).(proto.Message))
		}
		clearNextPageToken(acc)
	}
	return acc, nil
}

// do runs a unary RPC and writes the response in the active output format. It
// replaces the resp,err / if err / cc.write triplet repeated at every call site
// and routes output through commandContext.write (so --wait/-o/-q all apply).
func do[Req, Resp any](cmd *cobra.Command, cc *commandContext, method unaryMethod[Req, Resp], req *Req) error {
	msg, err := invoke(cmd, method, req)
	if err != nil {
		return err
	}
	return cc.write(msg)
}

// doList runs a list RPC. With --all it transparently follows next_page_token,
// merging every page's items into the first response and clearing the token so
// the rendered output looks like one complete result set.
func doList[Req, Resp any](cmd *cobra.Command, cc *commandContext, method unaryMethod[Req, Resp], req *Req, all bool) error {
	msg, err := invokeList(cmd, method, req, all || filtersRegion(cmd))
	if err != nil {
		return err
	}
	narrowToRegion(cmd, cc, msg)
	return cc.write(msg)
}

// ── --wait: poll the returned operation to a terminal state ─────────────────

// waitPoll is how long to wait before asking again. A variable so tests need not wait.
var waitPoll = 2 * time.Second

// waitRetry is how long one read of the operation may take before it is asked again.
const waitRetry = 30 * time.Second

// maybeWait inspects a response for an operation and, when --wait is set, polls
// the Operations service until the operation reaches a terminal state, returning
// the message to render in its place. A response that only names its operation
// beside a resource is rendered itself when the operation succeeded: the
// resource's name is what the next command needs.
//
// A message and an error together mean that the operation ended without success:
// the message is still the result, and the command fails.
func (c *commandContext) maybeWait(msg proto.Message) (proto.Message, error) {
	if !c.root.wait {
		return msg, nil
	}
	name := operationName(msg)
	if name == "" {
		return msg, nil
	}
	fmt.Fprintf(c.root.errOut(), "The request was accepted. Waiting for %s.\n", name)
	final, err := c.waitFor(name, c.root.waitTimeout)
	if err == nil && namesOperationBesideResource(msg) {
		return msg, nil
	}
	if final == nil {
		return msg, err // what was started has a name, and that is all there is to go by now
	}
	return final, err
}

// waitFor polls an operation until it ends. An answer that does not arrive says nothing about the
// operation, so it is asked again until the time is up. timeout 0 waits without a limit.
func (c *commandContext) waitFor(name string, timeout time.Duration) (*opsv1.GetOperationResponse, error) {
	client, err := c.opsClient()
	if err != nil {
		return nil, err
	}
	ctx := c.root.context()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	var last *opsv1.GetOperationResponse
	silent := false
	for {
		read, cancel := context.WithTimeout(ctx, waitRetry)
		resp, err := client.GetOperation(read, connect.NewRequest(&opsv1.GetOperationRequest{Name: name}))
		cancel()
		switch {
		case err == nil:
			last, silent = resp.Msg, false
			if ended, err := operationEnd(last.GetOperation()); ended {
				return last, err
			}
		case ctx.Err() != nil:
		case !worthAsking(err):
			return last, &exitError{code: exitCodeFor(connect.CodeOf(err)), cause: err, message: fmt.Sprintf(
				"the request was accepted, but how it ended could not be read (%s).\nLook with `metalhost ops get %s`. Do not send the request again before that.", errorText(err), name)}
		case !silent:
			silent = true
			fmt.Fprintf(c.root.errOut(), "The API does not answer (%s). Still waiting for %s.\n", errorText(err), name)
		}
		select {
		case <-ctx.Done():
			if c.root.context().Err() != nil {
				return last, c.root.context().Err()
			}
			return last, &exitError{code: exitGeneric, message: fmt.Sprintf(
				"timed out after %s. %s goes on; wait for it with `metalhost ops wait %s`.", timeout, name, name)}
		case <-time.After(waitPoll):
		}
	}
}

// operationEnd reports whether an operation has ended, and the error of one that did not succeed.
func operationEnd(op *opsv1.Operation) (bool, error) {
	switch op.GetState() {
	case opsv1.State_STATE_SUCCEEDED:
		return true, nil
	case opsv1.State_STATE_FAILED:
		message := op.GetName() + " failed"
		if text := strings.TrimSpace(op.GetErrorMessage()); text != "" {
			message += ": " + text
		}
		if reason := op.GetFailureReason(); reason != "" {
			message += " (" + reason + ")"
		}
		return true, &exitError{code: exitGeneric, message: message}
	case opsv1.State_STATE_CANCELLED:
		return true, &exitError{code: exitGeneric, message: op.GetName() + " was cancelled"}
	}
	return false, nil
}

// worthAsking reports whether a read that failed can succeed when it is sent again.
func worthAsking(err error) bool {
	switch connect.CodeOf(err) {
	case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeUnknown, connect.CodeInternal,
		connect.CodeResourceExhausted, connect.CodeAborted, connect.CodeCanceled:
		return true
	}
	return false
}

// operationName returns the resource name of an operation embedded in a response
// (an `operation` sub-message or an `operation_name`) or of an Operation message
// itself, else "".
func operationName(msg proto.Message) string {
	m := msg.ProtoReflect()
	fields := m.Descriptor().Fields()
	if fd := fields.ByName("operation"); fd != nil && fd.Kind() == protoreflect.MessageKind && !fd.IsList() && m.Has(fd) {
		return stringSubField(m.Get(fd).Message(), "name")
	}
	// The message may itself be an Operation. Other resources have a name and a state too (a
	// server, an order), and asking for one of those as an operation would fail a command whose
	// request already went through.
	if m.Descriptor().FullName() == (&opsv1.Operation{}).ProtoReflect().Descriptor().FullName() {
		return stringSubField(m, "name")
	}
	return stringSubField(m, "operation_name")
}

func namesOperationBesideResource(msg proto.Message) bool {
	m := msg.ProtoReflect()
	if stringSubField(m, "operation_name") == "" {
		return false
	}
	resource := false
	m.Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		resource = fd.Kind() == protoreflect.MessageKind
		return !resource
	})
	return resource
}

func stringSubField(m protoreflect.Message, name string) string {
	fd := m.Descriptor().Fields().ByName(protoreflect.Name(name))
	if fd == nil || fd.Kind() != protoreflect.StringKind {
		return ""
	}
	return m.Get(fd).String()
}

// ── pagination reflection helpers ───────────────────────────────────────────

func nextPageToken(msg proto.Message) string {
	return stringSubField(msg.ProtoReflect(), "next_page_token")
}

func clearNextPageToken(msg proto.Message) {
	m := msg.ProtoReflect()
	if fd := m.Descriptor().Fields().ByName("next_page_token"); fd != nil {
		m.Clear(fd)
	}
}

func setPageToken(req proto.Message, token string) bool {
	m := req.ProtoReflect()
	fd := m.Descriptor().Fields().ByName("page_token")
	if fd == nil || fd.Kind() != protoreflect.StringKind {
		return false
	}
	m.Set(fd, protoreflect.ValueOfString(token))
	return true
}

// appendListItems appends the primary repeated-message field's items from src
// onto dst (used to merge paginated results).
func appendListItems(dst, src proto.Message) {
	dm, sm := dst.ProtoReflect(), src.ProtoReflect()
	fields := dm.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if !fd.IsList() || fd.Kind() != protoreflect.MessageKind {
			continue
		}
		for j, more := 0, sm.Get(fd).List(); j < more.Len(); j++ {
			dm.Mutable(fd).List().Append(more.Get(j))
		}
	}
}

func primaryRepeatedField(m protoreflect.Message) protoreflect.FieldDescriptor {
	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if fd.IsList() && fd.Kind() == protoreflect.MessageKind {
			return fd
		}
	}
	return nil
}

func regionGiven(cmd *cobra.Command) bool {
	f := cmd.Flag("region")
	return f != nil && f.Changed
}

// filtersRegion reports whether a list has to be read to its end, because the API does not filter by
// datacenter: a page of it can hold nothing of the one asked for. Whoever asks for a certain page
// gets that page.
func filtersRegion(cmd *cobra.Command) bool {
	for _, name := range []string{"limit", "page-token", "page-size"} {
		if f := cmd.Flag(name); f != nil && f.Changed {
			return false
		}
	}
	return regionGiven(cmd)
}

// narrowToRegion leaves the resources of other datacenters out of a list when --region was given
// and the API cannot do it. The profile's default region never narrows a list: that would hide
// resources without a word.
func narrowToRegion(cmd *cobra.Command, cc *commandContext, page proto.Message) {
	if !regionGiven(cmd) {
		return
	}
	m := page.ProtoReflect()
	fd := primaryRepeatedField(m)
	if fd == nil {
		return
	}
	one := fd.Message().Fields().ByName("datacenter_name")
	many := fd.Message().Fields().ByName("datacenters")
	if one == nil && (many == nil || many.Message() == nil || many.Message().Fields().ByName("datacenter_name") == nil) {
		return
	}
	in := func(item protoreflect.Message) bool {
		if one != nil {
			return item.Get(one).String() == cc.profile.Region
		}
		for i, list := 0, item.Get(many).List(); i < list.Len(); i++ {
			if stringSubField(list.Get(i).Message(), "datacenter_name") == cc.profile.Region {
				return true
			}
		}
		return false
	}
	list := m.Mutable(fd).List()
	kept := 0
	for i := 0; i < list.Len(); i++ {
		if in(list.Get(i).Message()) {
			list.Set(kept, list.Get(i))
			kept++
		}
	}
	if kept == 0 && list.Len() > 0 {
		fmt.Fprintf(cc.root.errOut(), "There are %d, but none in %s.\n", list.Len(), cc.profile.Region)
	}
	list.Truncate(kept)
}
