package ois

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-core/transport"
	"github.com/wyw-ai/loom-core/wire"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// SDK channels have a fixed logical peer instead of an exclusive socket.
// Ordinary WebSocket devices may not bind these channels.
func (s *Server) sdkPeerLocked(channel string) string {
	if s.cfg.Core == nil || channel == "" {
		return ""
	}
	name := s.state.Channels[channel].ExpectedHostID
	if name != "" && s.cfg.Core.Peers[name].Channel == channel {
		return name
	}
	return ""
}
func (s *Server) registerNative(w storage.Work) (string, outcome) {
	e := w.Command
	p, ok := s.cfg.Core.Peers[e.From]
	if !ok || e.RoutingKey != "" || p.Channel == "" || secretDigest(os.Getenv(p.ConsumerTokenEnv)) != w.Principal || !time.Now().Before(*e.Deadline) {
		return "", outcome{err: protocol.Err("FORBIDDEN", "SDK registration not permitted")}
	}
	var reg struct {
		Channel string             `json:"channel_id"`
		Apps    []protocol.AppInfo `json:"apps"`
	}
	if err := decodeJSONNumbers(e.Payload, &reg); err != nil || reg.Channel != p.Channel || reg.Apps == nil {
		return "", outcome{err: protocol.Err("INVALID_REQUEST", "invalid SDK registration")}
	}
	seen := map[string]bool{}
	for _, a := range reg.Apps {
		if !validID(a.App) || seen[a.App] || a.App == "oic" || a.Workspace != nil {
			return "", outcome{err: protocol.Err("INVALID_REQUEST", "invalid SDK application")}
		}
		seen[a.App] = true
		names := map[string]bool{}
		for _, event := range a.Events {
			if !validID(event.Name) || names[event.Name] {
				return "", outcome{err: protocol.Err("INVALID_REQUEST", "invalid SDK event")}
			}
			names[event.Name] = true
		}
		for _, m := range a.Actions {
			if !validID(m.Name) || names[m.Name] || m.InputSchema == nil {
				return "", outcome{err: protocol.Err("INVALID_REQUEST", "invalid SDK action")}
			}
			names[m.Name] = true
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sdkPeerLocked(p.Channel) != e.From {
		return "", outcome{err: protocol.Err("FORBIDDEN", "SDK channel is no longer authorized")}
	}
	if err := s.publishAppsLocked(p.Channel, protocol.HostInfo{ID: e.From}, reg.Apps, storage.Ownership{}); err != nil {
		return "", outcome{err: protocol.Err("INTERNAL_ERROR", "SDK publication failed")}
	}
	s.snapshots[p.Channel] = snapshot{Host: protocol.HostInfo{ID: e.From}, Apps: reg.Apps}
	body, _ := json.Marshal(map[string]any{"channel_id": p.Channel, "registered": true})
	return e.RequestID, outcome{result: body}
}

func (s *Server) acceptSDKEvent(ctx context.Context, id string, d transport.Delivery) error {
	e := d.Envelope
	peer := s.cfg.Core.Peers[e.From]
	invalid := func(reason string) error { return s.native.store.Quarantine(ctx, id, reason) }
	if e.Type != "oi.publish" || e.SchemaVersion != 1 || e.Event == nil || e.Event.Producer != e.From || e.Event.Realm != e.Realm || len(e.Subscriptions) != 1 || e.Subscriptions[0].ID != "oi.events" || e.Subscriptions[0].Revision != "1" || peer.Channel == "" || os.Getenv(peer.ConsumerTokenEnv) == "" {
		return invalid("untrusted SDK publication")
	}
	var item struct {
		Channel string         `json:"channel_id"`
		App     string         `json:"app"`
		Event   string         `json:"event"`
		Payload map[string]any `json:"payload"`
	}
	if decodeJSONNumbers(e.Payload, &item) != nil || item.Payload == nil || item.Channel != peer.Channel || !validID(item.App) || !validID(item.Event) {
		return invalid("invalid SDK event payload")
	}
	s.mu.Lock()
	err := s.refreshSharedLocked(ctx)
	snap, known := s.snapshots[item.Channel]
	s.mu.Unlock()
	if err != nil {
		return err
	}
	// Registration and publication can be read by different replicas. Leave
	// the packet pending for recovery while the initial registration commits.
	if !known && time.Since(e.CreatedAt) < time.Minute {
		return errors.New("waiting for SDK registration")
	}
	for _, app := range snap.Apps {
		if app.App != item.App || !app.Ready {
			continue
		}
		frame := protocol.Frame{EventID: e.Event.ID, Event: item.Event, Payload: item.Payload}
		out := s.publishEvent(ctx, nil, item.Channel, e.From, app, frame, &e, d.Raw)
		if out.err == nil {
			return nil
		}
		if out.err.Code == "UNAVAILABLE" {
			return out.err
		}
		return invalid(out.err.Code)
	}
	return invalid("SDK event source is not registered")
}

type nativeCallerKey struct{}

func (s *Server) invokeSDK(ctx context.Context, target, principal, instance, action string, args map[string]any, source Source, stable string) (string, outcome) {
	id := protocol.ID("call_")
	reject := func(code, msg string) (string, outcome) { return id, outcome{err: protocol.Err(code, msg)} }
	if s.native == nil || ctx.Err() != nil {
		return reject("CHANNEL_UNAVAILABLE", "SDK not available")
	}
	payload := map[string]any{"instance_ref": instance, "action": action, "arguments": args, "principal": principal, "expected_source": source}
	deadline := time.Now().UTC().Add(duration(s.cfg.Server.RequestTimeoutMS))
	if upstream, ok := ctx.Value(nativeCommandKey{}).(storage.Work); ok {
		if time.Now().After(*upstream.Command.Deadline) {
			return reject("DEADLINE_EXCEEDED", "expired command")
		}
		deadline = *upstream.Command.Deadline
		id = "call_" + upstream.ID
		if claims, ok := ctx.Value(nativeCallerKey{}).(map[string]any); ok {
			payload["caller_peer"] = upstream.Command.From
			payload["caller"] = claims
		}
	}
	decision := id
	if stable != "" {
		decision = stable
		payload["idempotency_key"] = stable
	}
	payload["decision_id"] = decision
	body, err := json.Marshal(payload)
	if err != nil {
		return reject("INVALID_REQUEST", "invalid arguments")
	}
	cfg := s.cfg.Core
	e := wire.Envelope{V: 1, Realm: cfg.Realm, From: cfg.Endpoint, To: target, Kind: "command", Type: "oi.invoke", SchemaVersion: 1, MessageID: protocol.ID("msg_"), RequestID: id, CreatedAt: time.Now().UTC(), Deadline: &deadline, Payload: body}
	return s.sendSDK(ctx, e)
}

func (s *Server) sendSDK(ctx context.Context, e wire.Envelope) (string, outcome) {
	id := e.RequestID
	reject := func(code, msg string) (string, outcome) { return id, outcome{err: protocol.Err(code, msg)} }
	ctx, cancel := context.WithDeadline(ctx, *e.Deadline)
	defer cancel()
	store := s.native.store
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		return reject("UNAVAILABLE", "cannot allocate SDK command")
	}
	defer tx.Rollback()
	if err = store.Issue(ctx, tx, e); err != nil {
		return reject("UNAVAILABLE", "cannot enqueue SDK command")
	}
	if err = tx.Commit(); err != nil {
		return reject("CALL_RESULT_UNKNOWN", "SDK command commit is unconfirmed")
	}
	for ctx.Err() == nil {
		r, err := store.Response(ctx, e)
		if errors.Is(err, sql.ErrNoRows) {
			pause(ctx, 25*time.Millisecond)
			continue
		}
		if err != nil {
			break
		}
		var response struct {
			ID     string          `json:"call_id"`
			Format string          `json:"result_format"`
			Result json.RawMessage `json:"result"`
			Error  *protocol.Error `json:"error"`
		}
		if json.Unmarshal(r.Payload, &response) != nil || response.ID != "" && response.ID != id {
			return reject("CALL_RESULT_UNKNOWN", "SDK response does not match request")
		}
		if r.Status == "unknown" {
			return reject("CALL_RESULT_UNKNOWN", "SDK execution is unconfirmed")
		}
		if r.Status != "succeeded" {
			if response.Error != nil {
				return id, outcome{err: response.Error}
			}
			return reject("EXECUTION_ERROR", "SDK command failed")
		}
		if response.ID != id || len(response.Result) == 0 || response.Error != nil {
			return reject("CALL_RESULT_UNKNOWN", "missing SDK result")
		}
		return id, outcome{result: response.Result, resultFormat: response.Format}
	}
	return reject("CALL_RESULT_UNKNOWN", "SDK result has not been confirmed")
}
