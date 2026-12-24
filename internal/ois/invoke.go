package ois

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type outcome struct {
	route        *protocol.ExecutionRoute
	localCalls   []localReceipt
	result       json.RawMessage
	resultFormat string
	err          *protocol.Error
}

type pendingCall struct {
	deviceScope string // only for an issuer-confirmed install on this connection
	source      Source
	native      *nativeParent
	conn        *connection
	format      string // captured from the fixed Action at dispatch, independent of later registrations
	done        chan outcome
	once        sync.Once
}

func (p *pendingCall) complete(value outcome) { p.once.Do(func() { p.done <- value }) }

func (p *pendingCall) result(frame protocol.Frame) outcome {
	if err := protocol.ValidateResult(p.format, frame); err != nil {
		if problem, ok := err.(*protocol.Error); ok {
			return outcome{err: problem}
		}
		return outcome{err: protocol.Err("EXECUTION_ERROR", "OIC returned an invalid result")}
	}
	return outcome{result: frame.Result, resultFormat: p.format}
}

func (s *Server) invoke(ctx context.Context, instanceRef, name string, arguments map[string]any, bearer string, secure bool, mcpIdentity string, expected *Source, idempotencyKey, expectedRevision string) (string, outcome) {
	s.mu.Lock()
	grantDigest, _ := ctx.Value(relayGrantKey{}).(string)
	svc, identity, authErr := s.authorizedBindingForGrantLocked(instanceRef, bearer, secure, mcpIdentity != "", grantDigest)
	if authErr == nil && mcpIdentity != "" && identity != mcpIdentity {
		authErr = protocol.Err("FORBIDDEN", "instance access changed during this request")
	}
	if authErr != nil {
		s.mu.Unlock()
		return "", outcome{err: authErr}
	}
	var source Source
	for _, member := range svc.Actions {
		if member.Name == name {
			source = member.Source
			break
		}
	}
	if source.Channel == "" {
		s.mu.Unlock()
		return "", outcome{err: protocol.Err("NOT_FOUND", "action is not present in this instance")}
	}
	if expected != nil && source != *expected {
		s.mu.Unlock()
		return "", outcome{err: protocol.Err("BINDING_CHANGED", "fixed source changed since discovery")}
	}
	if delegated, _ := ctx.Value(localMemberKey{}).(bool); delegated && !s.localMemberLocked(instanceRef, source) {
		s.mu.Unlock()
		return "", outcome{err: protocol.Err("FORBIDDEN", "this member cannot use local delegation")}
	}
	if source.App == "oic" {
		if p := s.state.Published[instanceRef]; !p.Management || p.Channel != source.Channel || expected == nil {
			s.mu.Unlock()
			return "", outcome{err: protocol.Err("FORBIDDEN", "requires a fixed authorized Host management source")}
		}
		identity = "oic-manager:" + identity
	}
	if slices.Contains(s.state.Channels[source.Channel].ManagedApps, source.App) {
		p := s.state.Published[instanceRef]
		if p.Channel != source.Channel || p.App != source.App {
			s.mu.Unlock()
			return "", outcome{err: protocol.Err("FORBIDDEN", "requires the managed publication")}
		}
	}
	if p, ok := s.state.Published[instanceRef]; ok && (expectedRevision != p.Revision || expected == nil) {
		s.mu.Unlock()
		return "", outcome{err: protocol.Err("BINDING_CHANGED", "fixed publication revision changed or missing")}
	}
	identity, authErr = s.workspaceIdentityLocked(instanceRef, name, identity, source, expected, expectedRevision)
	if authErr != nil {
		s.mu.Unlock()
		return "", outcome{err: authErr}
	}
	subject, subjectErr := s.resolveSubjectLocked(ctx, instanceRef, name, bearer, grantDigest)
	if subjectErr != nil {
		s.mu.Unlock()
		return "", outcome{err: subjectErr}
	}
	if s.closed {
		s.mu.Unlock()
		return "", outcome{err: protocol.Err("CHANNEL_UNAVAILABLE", "server is closing")}
	}
	tools, _ := ctx.Value(delegatedToolsKey{}).(*[]protocol.ToolDescriptor)
	if tools != nil && (parentFrom(ctx) == nil || !slices.Contains(s.state.Channels[source.Channel].DelegateActions, source.App+"."+source.Action) || s.sdkPeerLocked(source.Channel) != "") {
		s.mu.Unlock()
		return "", outcome{err: protocol.Err("FORBIDDEN", "tool discovery requires an authorized delegated executor")}
	}
	if target := s.sdkPeerLocked(source.Channel); target != "" {
		if _, ready := s.catalogActionLocked(source); !ready {
			s.mu.Unlock()
			return "", outcome{err: protocol.Err("APP_UNAVAILABLE", "SDK member not available")}
		}
		s.mu.Unlock()
		return s.invokeSDK(ctx, target, identity, instanceRef, name, arguments, source, idempotencyKey)
	}
	c := s.live[source.Channel]
	if c == nil {
		if _, native := ctx.Value(nativeCommandKey{}).(storage.Work); native {
			s.mu.Unlock()
			return "", outcome{err: protocol.Err("OWNERSHIP_CHANGED", "channel owner changed")}
		}
		if s.native != nil && s.remote[source.Channel] != nil {
			credentialEnv := svc.Access.CredentialEnv
			if s.isManagerLocked(instanceRef) {
				credentialEnv = s.cfg.Workspaces.ManagementCredentialEnv
			} else if s.state.WorkspaceHosts[instanceRef] != "" {
				credentialEnv = s.cfg.Workspaces.CredentialEnv
			}
			_, paired := s.state.ConsumerGrants[secretDigest(bearer)]
			req := execRequest{InstanceRef: instanceRef, Action: name, Arguments: arguments, ExpectedSource: &source, ExpectedRevision: expectedRevision, IdempotencyKey: idempotencyKey}
			scope := relayScope{Paired: paired, Secure: secure, MCPIdentity: mcpIdentity, Access: s.state.Bindings[instanceRef].Access, Environment: credentialEnv, Host: s.state.Channels[source.Channel].ExpectedHostID}
			scope.Delegated, _ = ctx.Value(localMemberKey{}).(bool)
			s.mu.Unlock()
			return s.relay(ctx, req, scope, bearer)
		}
		s.mu.Unlock()
		return "", outcome{err: protocol.Err("CHANNEL_UNAVAILABLE", "fixed channel is offline; call was not delivered")}
	}
	action, available := s.readyActionLocked(source)
	if !available {
		s.mu.Unlock()
		return "", outcome{err: protocol.Err("APP_UNAVAILABLE", "fixed Action is not ready; call was not delivered")}
	}
	if ctx.Err() != nil {
		s.mu.Unlock()
		return "", outcome{err: protocol.Err("CANCELLED", "call cancelled before delivery")}
	}
	id := protocol.ID("call_")
	p := &pendingCall{conn: c, source: source, native: parentFrom(ctx), format: action.ResultFormat, done: make(chan outcome, 1)}
	frame := protocol.Frame{Type: "invoke", CallID: id, App: source.App, Action: source.Action, Input: arguments, Context: protocol.Context{AccessIdentity: identity, InstanceRef: instanceRef}}
	if grantErr := s.bindExecutionLocked(ctx, instanceRef, name, bearer, secure, svc.Access.CredentialEnv, source, &frame); grantErr != nil {
		s.mu.Unlock()
		return "", outcome{err: grantErr}
	}
	s.pending[id] = p
	frame.Context.Subject = subject
	frame.Context.ActionRevision = action.Revision
	frame.Context.Tools = tools
	frame.Context.BindingRevision = expectedRevision
	// Public binding and access checks above always use the OIS instance ID.
	// A delegated instance validates against its Host-local publication.
	if pub := s.state.Published[instanceRef]; pub.Aggregate {
		frame.Context.InstanceRef = pub.localID(instanceRef)
	}
	if s.isManagerLocked(instanceRef) || source.App == "oic" || slices.Contains(s.state.Channels[source.Channel].ManagedApps, source.App) {
		frame.Context.IdempotencyKey = idempotencyKey
	} else {
		if idempotencyKey != "" {
			// Derive only on the dispatching replica, using the authorized
			// identity and public instance. Do not include call IDs or arguments:
			// the App must see the same key on retries and detect conflicts.
			frame.Context.IdempotencyKey = storage.Digest("oi.app.idempotency.v1", identity, instanceRef, idempotencyKey)
		}

	}
	s.mu.Unlock()
	return s.deliverPending(ctx, p, frame)
}

// The fixed source, actor and pending call must have been bound under s.mu.
// Normal Instances and owner-scoped device commands share the same ownership,
// cancellation and result handling. Neither path replays an uncertain call.
func (s *Server) deliverPending(ctx context.Context, p *pendingCall, frame protocol.Frame) (string, outcome) {
	id, c := frame.CallID, p.conn
	defer func() { s.mu.Lock(); delete(s.pending, id); s.mu.Unlock() }()
	// Business input is intentionally not validated against the consumer schema.
	// OIC binds it using the local Action declaration, including light coercion.
	wire, err := protocol.MarshalFrame(frame, false)
	if err != nil {
		return id, outcome{err: protocol.Err("INVALID_ARGUMENT", "invoke exceeds the channel frame limit; call was not delivered")}
	}
	if err := s.checkDispatch(ctx, c); err != nil {
		return id, outcome{err: err}
	}
	if err := c.sendMessage(wire); err != nil {
		c.close()
		return id, outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "connection failed while delivering the call; execution is unknown")}
	}
	if frame.ExecutionRoute != nil && frame.ExecutionRoute.Mode == "device" {
		s.executionForwards.Add(1)
	}
	select {
	case result := <-p.done:
		return id, result
	case <-ctx.Done():
		select {
		case result := <-p.done:
			return id, result
		default:
		}
		if err := c.send(protocol.Frame{Type: "cancel", CallID: id}); err != nil {
			c.close()
			return id, outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "cancellation could not be delivered")}
		}
		// Let the execution owner settle cancellation against result publication.
		// Never equate sending a cancel frame with successful process termination.
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case result := <-p.done:
			return id, result
		case <-timer.C:
			return id, outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "cancellation outcome was not confirmed")}
		}
	}
}

type execRequest struct {
	ExpectedRevision string         `json:"expected_revision,omitempty"`
	InstanceRef      string         `json:"instance_ref"`
	Action           string         `json:"action"`
	Arguments        map[string]any `json:"arguments"`
	ExpectedSource   *Source        `json:"expected_source,omitempty"`
	IdempotencyKey   string         `json:"idempotency_key,omitempty"`
}

func (s *Server) restExec(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	var req execRequest
	if err := readJSON(w, r, &req); err != nil {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "invalid execution request"))
		return
	}
	if len(req.IdempotencyKey) > 200 {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "idempotency_key exceeds 200 bytes"))
		return
	}
	if req.InstanceRef == "" || req.Action == "" || req.Arguments == nil {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "instance_ref, action and an arguments object are required"))
		return
	}
	// A broken HTTP socket does not reliably express user cancellation. Calls
	// have their own server deadline and are never automatically replayed.
	ctx, cancel := context.WithTimeout(context.Background(), duration(s.cfg.Server.RequestTimeoutMS))
	defer cancel()
	id, result := s.invoke(ctx, req.InstanceRef, req.Action, req.Arguments, token(r), r.TLS != nil, "", req.ExpectedSource, req.IdempotencyKey, req.ExpectedRevision)
	if result.err != nil {
		writeError(w, errorStatus(result.err), id, result.err)
		return
	}
	response := struct {
		CallID       string          `json:"call_id"`
		ResultFormat string          `json:"result_format,omitempty"`
		Result       json.RawMessage `json:"result"`
	}{CallID: id, Result: result.result}
	if result.resultFormat == protocol.FormatContent {
		response.ResultFormat = result.resultFormat
	}
	if !writeBoundedJSON(w, http.StatusOK, response) {
		writeError(w, 422, id, protocol.Err("RESULT_TOO_LARGE", "result exceeds the HTTP response budget"))
	}
}

func (s *Server) Status() any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	apps, ready := 0, 0
	for ch, snap := range s.snapshots {
		for _, a := range snap.Apps {
			apps++
			if a.Ready && s.live[ch] != nil && s.live[ch].registered {
				ready++
			}
		}
	}
	return map[string]any{
		"running": !s.closed, "listen": s.cfg.Server.Listen,
		"channels":           map[string]int{"configured": len(s.state.Channels), "online": len(s.live)},
		"apps":               map[string]int{"registered": apps, "available": ready},
		"instances":          len(s.state.Bindings),
		"execution_forwards": s.executionForwards.Load(),
	}
}
