package oic

import (
	"context"
	"encoding/json"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// The scope transaction is entirely Host-local. The owner sees only the
// pinned target and trusted context. A lease of uncertain outcome must stay
// pinned until the owner can verify that the child has stopped.
func scopedCall(ctx context.Context, owner, child *worker, req protocol.Frame, app, action string) protocol.Frame {
	// The child owns business validation. Reject malformed input or a
	// read-only mutation before taking a scope with allocation side effects.
	check := req
	check.CallID = protocol.ID("validate_")
	check.Type = "validate_scope"
	check.Context.Subject = nil
	if result := child.call(ctx, check); result.Error != nil {
		return protocol.Frame{Type: "error", CallID: req.CallID, Error: result.Error}
	}
	if ctx.Err() != nil {
		return workerError(req.CallID, "CALL_CANCELLED", "cancelled before acquiring a scope")
	}
	lease := protocol.ID("scope_")
	scope := protocol.Frame{Type: "invoke", Handler: "acquire_scope", CallID: lease,
		Context: req.Context, Input: map[string]any{"app": app, "action": action, "call": req.CallID}}
	out := owner.call(ctx, scope)
	if out.Error != nil {
		return protocol.Frame{Type: "error", CallID: req.CallID, Error: out.Error}
	}
	if json.Unmarshal(out.Result, &req.Context.Scope) != nil || req.Context.Scope == nil || len(*req.Context.Scope) == 0 {
		return workerError(req.CallID, "SCOPE_UNAVAILABLE", "owner did not supply a scope")
	}
	// The worker needs an execution handle, not the subject's authority.
	req.Context.Subject = nil
	req.Context.BindingRevision = ""
	if ctx.Err() != nil {
		out = workerError(req.CallID, "CALL_CANCELLED", "cancelled before execution")
	} else {
		out = child.call(ctx, req)
	}
	if out.Error == nil || out.Error.Code != "CALL_RESULT_UNKNOWN" {
		release, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		owner.call(release, protocol.Frame{Type: "invoke", CallID: protocol.ID("release_"),
			Handler: "release_scope", Input: map[string]any{"lease": lease}})
	}
	return out
}
