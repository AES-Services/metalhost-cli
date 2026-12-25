package command

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"
)

// The dynamic engine calls any Metalhost RPC purely from its proto descriptor —
// no per-service Go. It speaks the Connect unary protocol over the SDK's
// authenticated HTTP client, marshaling requests/responses as proto-JSON into
// dynamicpb messages. This is what lets the resource registry be discovered
// from descriptors instead of hand-written.

// dynamicCall invokes the unary method described by md with the given request
// message, returning the response as a dynamicpb message (a proto.Message that
// the existing renderers already understand).
func (c *commandContext) dynamicCall(ctx context.Context, md protoreflect.MethodDescriptor, req proto.Message) (proto.Message, error) {
	cfg, err := c.sdkConfig()
	if err != nil {
		return nil, err
	}
	body, err := protojson.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	svc, ok := md.Parent().(protoreflect.ServiceDescriptor)
	if !ok {
		return nil, fmt.Errorf("method %s has no parent service", md.FullName())
	}
	address := cfg.BaseURL() + "/" + string(svc.FullName()) + "/" + string(md.Name())

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Connect-Protocol-Version", "1")

	httpResp, err := cfg.Client().Do(httpReq)
	if err != nil {
		return nil, requestError(err)
	}
	defer httpResp.Body.Close()
	respBody, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return nil, requestError(err)
	}

	if httpResp.StatusCode != http.StatusOK {
		return nil, connectErrorFromJSON(httpResp.StatusCode, respBody)
	}

	out := dynamicpb.NewMessage(md.Output())
	if err := decodeResponse(respBody, out); err != nil {
		return nil, fmt.Errorf("could not decode the server response: %w", err)
	}
	return out, nil
}

// requestError is a request that got no answer, with the code the generated clients give it.
func requestError(err error) error {
	var coded *connect.Error
	if errors.As(err, &coded) {
		return coded
	}
	code := connect.CodeUnavailable
	switch {
	case errors.Is(err, context.Canceled):
		code = connect.CodeCanceled
	case errors.Is(err, context.DeadlineExceeded):
		code = connect.CodeDeadlineExceeded
	}
	var failed *url.Error
	if errors.As(err, &failed) {
		err = failed.Err // without the method and the address of the call
	}
	return connect.NewError(code, err)
}

// connectErrorFromJSON turns a Connect error body ({"code","message"}) into a
// *connect.Error so the central HandleError mapping (exit codes + hints) works.
// An answer without such a body does not come from the API but from something in
// front of it: then the HTTP status says what happened, as in the generated clients.
func connectErrorFromJSON(status int, body []byte) error {
	var payload struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &payload)
	code, msg := connectCodeFromString(payload.Code), payload.Message
	if payload.Code == "" {
		code = connectCodeFromStatus(status)
	}
	if msg == "" {
		msg = strings.TrimSpace(fmt.Sprintf("%d %s", status, http.StatusText(status)))
	}
	ce := connect.NewError(code, errors.New(msg))
	if info := errorInfoFromJSON(body); info.Reason != "" || info.RequestID != "" {
		return &reasonedError{err: ce, info: info}
	}
	return ce
}

func connectCodeFromStatus(status int) connect.Code {
	switch status {
	case http.StatusBadRequest:
		return connect.CodeInternal
	case http.StatusUnauthorized:
		return connect.CodeUnauthenticated
	case http.StatusForbidden:
		return connect.CodePermissionDenied
	case http.StatusNotFound:
		return connect.CodeUnimplemented
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return connect.CodeUnavailable
	default:
		return connect.CodeUnknown
	}
}

func connectCodeFromString(s string) connect.Code {
	switch s {
	case "canceled":
		return connect.CodeCanceled
	case "invalid_argument":
		return connect.CodeInvalidArgument
	case "deadline_exceeded":
		return connect.CodeDeadlineExceeded
	case "not_found":
		return connect.CodeNotFound
	case "already_exists":
		return connect.CodeAlreadyExists
	case "permission_denied":
		return connect.CodePermissionDenied
	case "resource_exhausted":
		return connect.CodeResourceExhausted
	case "failed_precondition":
		return connect.CodeFailedPrecondition
	case "aborted":
		return connect.CodeAborted
	case "out_of_range":
		return connect.CodeOutOfRange
	case "unimplemented":
		return connect.CodeUnimplemented
	case "internal":
		return connect.CodeInternal
	case "unavailable":
		return connect.CodeUnavailable
	case "data_loss":
		return connect.CodeDataLoss
	case "unauthenticated":
		return connect.CodeUnauthenticated
	default:
		return connect.CodeUnknown
	}
}

// ── descriptor discovery ────────────────────────────────────────────────────

// findMethod locates a unary method descriptor by service+method name across
// all registered proto files (the SDK gen packages register themselves on
// import). serviceSuffix matches the end of the service full name, e.g.
// "ComputeService".
func findMethod(serviceSuffix, method string) (protoreflect.MethodDescriptor, error) {
	var found protoreflect.MethodDescriptor
	protoregistry.GlobalFiles.RangeFiles(func(fd protoreflect.FileDescriptor) bool {
		svcs := fd.Services()
		for i := 0; i < svcs.Len(); i++ {
			svc := svcs.Get(i)
			if !strings.HasSuffix(string(svc.FullName()), serviceSuffix) {
				continue
			}
			if m := svc.Methods().ByName(protoreflect.Name(method)); m != nil {
				found = m
				return false
			}
		}
		return true
	})
	if found == nil {
		return nil, fmt.Errorf("method %s/%s not found in registered descriptors", serviceSuffix, method)
	}
	return found, nil
}

// newRequest builds a dynamicpb request message for md's input, setting the
// named string fields (skipping any the input doesn't declare).
func newRequest(md protoreflect.MethodDescriptor, stringFields map[string]string) proto.Message {
	msg := dynamicpb.NewMessage(md.Input())
	fields := md.Input().Fields()
	for name, val := range stringFields {
		if val == "" {
			continue
		}
		fd := fields.ByName(protoreflect.Name(name))
		if fd == nil || fd.Kind() != protoreflect.StringKind {
			continue
		}
		msg.Set(fd, protoreflect.ValueOfString(val))
	}
	return msg
}
