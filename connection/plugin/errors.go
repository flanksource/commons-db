package plugin

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/flanksource/clicky/jsonrpc"
)

// Reason is why a plugin refused, for a host to act on.
type Reason string

const (
	ReasonNotFound Reason = "not_found"
	// ReasonAuthRequired is a sign-in the user must do; Error.Command does it.
	ReasonAuthRequired Reason = "auth_required"
	// ReasonApprovalRequired is a grant someone must give, at Error.URL.
	ReasonApprovalRequired Reason = "approval_required"
	ReasonDenied           Reason = "denied"
	// ReasonUnavailable may pass: the same request can be retried.
	ReasonUnavailable Reason = "unavailable"
	ReasonUnsupported Reason = "unsupported"
)

// codeRefused is the JSON-RPC code of every Error; Reason tells them apart.
const codeRefused = -32001

// Error is a plugin's refusal.
type Error struct {
	Reason  Reason `json:"reason"`
	Message string `json:"-"`
	Command string `json:"command,omitempty"`
	URL     string `json:"url,omitempty"`
}

func (e *Error) Error() string {
	message := e.Message
	if e.Command != "" {
		message += "; run: " + e.Command
	}
	if e.URL != "" {
		message += "; approve it at " + e.URL
	}
	return message
}

// Refuse is an Error of reason.
func Refuse(reason Reason, format string, args ...any) *Error {
	return &Error{Reason: reason, Message: fmt.Sprintf(format, args...)}
}

// ReasonOf is why a plugin refused; "" for any other error.
func ReasonOf(err error) Reason {
	var refused *Error
	if errors.As(err, &refused) {
		return refused.Reason
	}
	return ""
}

// toRPC is err as it crosses the wire.
func toRPC(err error) error {
	var refused *Error
	if !errors.As(err, &refused) {
		return err
	}
	data, marshalErr := json.Marshal(refused)
	if marshalErr != nil {
		return marshalErr
	}
	return &jsonrpc.RPCError{Code: codeRefused, Message: refused.Message, Data: data}
}

// fromRPC is toRPC undone.
func fromRPC(err error) error {
	var rpcErr *jsonrpc.RPCError
	if !jsonrpc.AsRPCError(err, &rpcErr) {
		return err
	}
	if rpcErr.Code == jsonrpc.CodeMethodNotFound {
		return Refuse(ReasonUnsupported, "%s", rpcErr.Message)
	}
	var refused Error
	if rpcErr.Code != codeRefused || json.Unmarshal(rpcErr.Data, &refused) != nil || refused.Reason == "" {
		return err
	}
	refused.Message = rpcErr.Message
	return &refused
}
