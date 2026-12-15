// Package oic connects an embedded host to an OIS over WS/WSS.
// No local daemon, configuration files or worker subprocesses are required.
package oic

import (
	"context"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Public wire types share one representation with OIS and independent OIC.
// Only the host owns its handler table, application state and authorization.
type (
	Frame              = protocol.Frame
	Error              = protocol.Error
	HostInfo           = protocol.HostInfo
	AppInfo            = protocol.AppInfo
	ActionInfo         = protocol.ActionInfo
	EventInfo          = protocol.EventInfo
	ServiceDeclaration = protocol.ServiceDeclaration
	Publication        = protocol.Publication
	PublishedMember    = protocol.PublishedMember
	Source             = protocol.Source
	Caller             = protocol.Context
	ExecutionGrant     = protocol.ExecutionGrant
	ExecutionRoute     = protocol.ExecutionRoute
	ToolDescriptor     = protocol.ToolDescriptor
)

const (
	Version       = protocol.Version
	FormatJSON    = protocol.FormatJSON
	FormatContent = protocol.FormatContent
	MaxFrameBytes = protocol.MaxFrameBytes
)

// Handlers run concurrently. Invoke receives the authenticated caller in
// Frame.Context. Event must acknowledge only after the host has accepted the
// event. Cancellation is delivered via ctx. Never retain a transport credential
// in a descriptor, a handler result or an application input.
type Handlers struct {
	Revoke func(Frame)
	Invoke func(ctx context.Context, call Frame) Frame
	Event  func(ctx context.Context, event Frame) Frame
}

// Result makes a JSON reply. Serve binds it to the incoming call ID.
func Result(value any) Frame { return protocol.ResultFrame("", value) }

// Failure reports a typed application error in the original reply.
func Failure(code, message string) Frame {
	return Frame{Type: "error", Error: protocol.Err(code, message)}
}
