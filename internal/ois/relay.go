package ois

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// An HTTP/MCP or device request can land on any replica. Only a digest
// crosses the ownership boundary. Never write the bearer into a job.
type relayGrantKey struct{}
type relayScope struct {
	DeviceRecipient string         `json:"device_recipient,omitempty"`
	DeviceRegistry  bool           `json:"device_registry,omitempty"`
	Execution       *executionCall `json:"execution,omitempty"`
	Origin          *appOrigin     `json:"origin,omitempty"`
	Delegated       bool           `json:"delegated,omitempty"`
	MCP             *mcpWork       `json:"mcp,omitempty"`
	Paired          bool           `json:"paired"`
	Secure          bool           `json:"secure"`
	MCPIdentity     string         `json:"mcp_identity,omitempty"`
	Environment     string         `json:"environment"`
	Access          Access         `json:"access"`
	Host            string         `json:"host"`
}

func (s *Server) relay(ctx context.Context, req execRequest, scope relayScope, bearer string) (string, outcome) {
	reject := func(code, msg string) (string, outcome) { return "", outcome{err: protocol.Err(code, msg)} }
	store := s.native.store
	id := protocol.ID("relay_")
	if work, ok := ctx.Value(mcpWorkKey{}).(mcpWork); ok {
		scope.MCP = &work
	}
	s.mu.RLock()
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		s.mu.RUnlock()
		return reject("UNAVAILABLE", "cannot reserve a delivery")
	}
	principal := secretDigest(bearer)
	if digest, _ := ctx.Value(relayGrantKey{}).(string); digest != "" {
		principal = digest
		scope.Paired = true
	}
	if call, ok := ctx.Value(executionKey{}).(executionCall); ok {
		scope.Execution = &call
	}
	key, err := s.queueLocal(ctx, tx, localJob{Relay: &scope, Request: req}, principal, id)
	s.mu.RUnlock()
	if err != nil {
		tx.Rollback()
		return reject("UNAVAILABLE", "cannot enqueue request")
	}
	if err = tx.Commit(); err != nil {
		return reject("CALL_RESULT_UNKNOWN", "request commit unconfirmed")
	}
	if scope.Execution != nil {
		return s.awaitRelayInterval(ctx, key, id, 4*time.Millisecond)
	}
	return s.awaitRelay(ctx, key, id)
}

func (s *Server) awaitRelay(ctx context.Context, key, id string) (string, outcome) {
	return s.awaitRelayInterval(ctx, key, id, 20*time.Millisecond)
}
func (s *Server) awaitRelayInterval(ctx context.Context, key, id string, interval time.Duration) (string, outcome) {
	store := s.native.store
	for ctx.Err() == nil {
		receipt, err := store.LocalResponse(ctx, key)
		if errors.Is(err, sql.ErrNoRows) {
			pause(ctx, interval)
			continue
		}
		if err != nil {
			break
		}
		var result struct {
			ID     string          `json:"call_id"`
			Format string          `json:"result_format"`
			Result json.RawMessage `json:"result"`
			Error  *protocol.Error `json:"error"`
		}
		if receipt.RequestID != id || json.Unmarshal(receipt.Payload, &result) != nil {
			break
		}
		return result.ID, outcome{result: result.Result, resultFormat: result.Format, err: result.Error}
	}
	return id, outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "delivery could not be confirmed")}
}
func (s *Server) executeRelay(ctx context.Context, w storage.Work, job localJob) (string, outcome) {
	req, scope := job.Request, job.Relay
	if scope.DeviceRecipient != "" {
		ctx, cancel := context.WithDeadline(ctx, *w.Command.Deadline)
		defer cancel()
		if p := s.cfg.DeviceInvites; p == nil || !matchesIssuerDigest(p, w.Principal) ||
			*req.ExpectedSource != (Source{Channel: scope.Host, App: "oic", Action: req.Action}) {
			return "", outcome{err: protocol.Err("FORBIDDEN", "device issuer or channel changed")}
		}
		// The owner repeats enrollment, device consent and action checks.
		ctx = context.WithValue(ctx, nativeCommandKey{}, w)
		return s.invokeDevice(ctx, scope.DeviceRecipient, *req.ExpectedSource, req.Arguments, "")
	}
	s.mu.RLock()
	svc, ok := s.state.Bindings[req.InstanceRef]
	valid := ok && svc.Access == scope.Access && s.state.Channels[req.ExpectedSource.Channel].ExpectedHostID == scope.Host
	s.mu.RUnlock()
	bearer := ""
	ctx, cancel := context.WithDeadline(ctx, *w.Command.Deadline)
	defer cancel()
	if scope.Origin != nil {
		s.mu.RLock()
		var consumer AppConsumer
		var allowed bool
		if scope.DeviceRegistry {
			consumer, allowed = s.registryScopeLocked(*scope.Origin, req.InstanceRef, req.Action, req.ExpectedSource)
		} else {
			consumer, allowed = s.appScopeLocked(*scope.Origin, req.InstanceRef)
		}
		s.mu.RUnlock()
		bearer = consumer.token(req.InstanceRef)
		valid = valid && allowed && scope.Origin.principal(bearer) == w.Principal
		ctx, stop := s.watchCancellation(ctx, w.ID)
		defer stop()
		if !valid {
			return "", outcome{err: protocol.Err("FORBIDDEN", "App consumer authorization changed")}
		}
		ctx = context.WithValue(ctx, nativeCommandKey{}, w)
		return s.invoke(ctx, req.InstanceRef, req.Action, req.Arguments, bearer, true, "", req.ExpectedSource, req.IdempotencyKey, req.ExpectedRevision)
	}
	if scope.Paired {
		ctx = context.WithValue(ctx, relayGrantKey{}, w.Principal)
	} else {
		if scope.Environment != "" {
			bearer = os.Getenv(scope.Environment)
		}
		valid = valid && secretDigest(bearer) == w.Principal
	}
	if !valid {
		return "", outcome{err: protocol.Err("BINDING_CHANGED", "relay binding changed")}
	}
	ctx = context.WithValue(ctx, nativeCommandKey{}, w)
	if scope.Delegated {
		ctx = context.WithValue(ctx, localMemberKey{}, true)
	}
	if scope.Execution != nil {
		ctx = context.WithValue(ctx, executionKey{}, *scope.Execution)
	}
	if scope.MCP != nil {
		tracked, stop := s.watchMCP(ctx, *scope.MCP)
		defer stop()
		ctx = tracked
	}
	return s.invoke(ctx, req.InstanceRef, req.Action, req.Arguments, bearer, scope.Secure, scope.MCPIdentity, req.ExpectedSource, req.IdempotencyKey, req.ExpectedRevision)
}
