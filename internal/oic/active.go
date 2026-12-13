package oic

import (
	"context"
	"encoding/json"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Worker-supplied identity, channel and credentials are never forwarded. This
// lookup also excludes processes left behind by an unload or replacement.
func (h *Host) handleWorkerRequest(w *worker, f protocol.Frame) protocol.Frame {
	ctx, cancel := context.WithTimeout(h.ctx, time.Minute)
	defer cancel()
	// A worker may issue register_actions immediately after ready. Host loading
	// publishes the instance atomically, possibly just after this read.
	app := ""
	for i := 0; ; i++ {
		h.mu.RLock()
		app = ""
		for id, a := range h.apps {
			for _, runtime := range a.workers {
				if runtime == w {
					app = id
					break
				}
			}
			if app != "" {
				break
			}
		}
		if !w.alive.Load() || h.closed {
			h.mu.RUnlock()
			return workerError(f.CallID, "FORBIDDEN", "inactive App")
		}
		// A startup subscription can precede both the initial link and
		// the registration ACK. Wait for the exact instance on its link.
		if f.Type == "subscribe" && f.ParentCallID == "" && h.awaitingRegistrationLocked(app, f.Connection) {
			notify := h.registered
			h.mu.RUnlock()
			select {
			case <-notify:
				continue
			case <-w.done:
			case <-ctx.Done():
			}
			return workerError(f.CallID, "CHANNEL_UNAVAILABLE", "App registration unavailable")
		}
		if app != "" || i >= 100 {
			break
		}
		h.mu.RUnlock()
		time.Sleep(10 * time.Millisecond)
	}
	if f.Type == "publish" && app != "" {
		event, ok := h.apps[app].spec.definition.Events[f.Event]
		if !ok || (event.Schema != nil && !validEventPayload(f.Payload, event.Schema)) {
			h.mu.RUnlock()
			return workerError(f.CallID, "INVALID_ARGUMENT", "event type is not declared or payload does not match its schema")
		}
	}
	peer := h.peers[f.Connection]
	r := h.calls[f.ParentCallID]
	validParent := r != nil && r.worker == w && r.app == h.apps[app] && r.finished.IsZero()
	if validParent {
		peer = r.origin
		if peer != nil {
			if f.Connection != "" && f.Connection != peer.profile.Name {
				h.mu.RUnlock()
				return workerError(f.CallID, "ACCESS_DENIED", "cannot transfer parent to another OIS")
			}
			f.ParentCallID = r.wireID
		}
	} else if f.Connection == "" {
		if len(h.linkConfigLocked().profiles()) == 1 {
			for _, p := range h.peers {
				peer = p
			}
		}
	}
	if peer != nil && app != "" && f.Type != "register_actions" && f.Target != "host" {
		snap := peer.confirmed[app]
		if h.peers[peer.profile.Name] != peer || snap.app != h.apps[app] || snap.ack != snap.app.publication {
			h.mu.RUnlock()
			return workerError(f.CallID, "CHANNEL_UNAVAILABLE", "App has not been registered on this connection")
		}
	}
	h.mu.RUnlock()
	id := f.CallID
	if app == "" || id == "" || len(id) > 200 || ((f.ParentCallID != "" || f.Target == "caller") && !validParent) {
		return workerError(id, "FORBIDDEN", "inactive App or parent call")
	}
	if peer != nil {
		ctx = context.WithValue(ctx, originKey{}, peer)
	}
	f.Connection = ""
	f.App = app
	f.WorkerID = w.identity
	if f.Type == "publish" && f.EventID == "" {
		f.EventID = id
	}
	f.ChannelID = ""
	f.HostID = ""
	f.Context = protocol.Context{}
	if f.Type == "register_actions" {
		return h.handleRegisterActions(ctx, app, f, w)
	}
	if f.Type == "request" && f.Target == "host" {
		return h.handleHostRequest(ctx, app, f, w)
	}
	if peer == nil {
		return workerError(id, "CHANNEL_UNAVAILABLE", "Host connection is offline")
	}

	f.ChildID = id
	var done <-chan struct{}
	if validParent {
		done = r.done
	}
	go func() {
		select {
		case <-w.done:
			cancel()
		case <-done:
			cancel()
		case <-ctx.Done():
		}
	}()
	reply, err := peer.Request(ctx, f)
	if err != nil {
		if reply.Error != nil {
			return protocol.Frame{Type: "error", CallID: id, Error: reply.Error}
		}
		return workerError(id, "CALL_RESULT_UNKNOWN", "connection lost or call expired")
	}
	return protocol.Frame{Type: "result", CallID: id, Result: reply.Result, ResultFormat: reply.ResultFormat}
}

func (h *Host) awaitingRegistrationLocked(app, connection string) bool {
	p, err := h.linkConfigLocked().profile(connection)
	if err != nil || p.Paused || (app != "" && !p.allows(app, "")) {
		return false
	}
	peer := h.peers[p.Name]
	a := h.apps[app]
	return peer == nil || a == nil || peer.confirmed[app] != (appSnapshot{a, a.publication})
}

// Delivery is pinned to the worker that subscribed. An instance restart
// cannot silently redirect an in-flight event to another worker.
func (h *Host) dispatchEvent(parent context.Context, peer *connection, f protocol.Frame) protocol.Frame {
	h.mu.RLock()
	if f.App == "oic" && h.peers[peer.profile.Name] == peer {
		h.mu.RUnlock()
		return peer.deliverLocalEvent(f)
	}
	var target *worker
	if app := h.apps[f.App]; h.peers[peer.profile.Name] == peer && peer.profile.allows(f.App, "") && app != nil && f.WorkerID != "" {
		for _, w := range app.workers {
			if w.identity == f.WorkerID {
				target = w
				break
			}
		}
	}
	h.mu.RUnlock()
	if target == nil {
		return workerError(f.CallID, "APP_UNAVAILABLE", "subscription worker is offline")
	}
	ctx, cancel := context.WithTimeout(parent, time.Minute)
	defer cancel()
	f.WorkerID = ""
	return target.call(ctx, f)
}

// Event payloads are facts. Unlike Action input, they are never defaulted,
// renamed or coerced on the way to the service.
func validEventPayload(value any, s map[string]any) bool {
	switch s["type"] {
	case "string":
		_, ok := value.(string)
		return ok
	case "integer":
		_, ok := integerValue(value)
		return ok
	case "number":
		switch value.(type) {
		case json.Number, float64:
			return true
		}
		_, ok := integerValue(value)
		return ok
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "array":
		values, ok := value.([]any)
		if !ok {
			return false
		}
		if item, ok := s["items"].(map[string]any); ok {
			for _, v := range values {
				if !validEventPayload(v, item) {
					return false
				}
			}
		}
		return true
	case "object":
		m, ok := value.(map[string]any)
		if !ok || m == nil {
			return false
		}
		required, _ := s["required"].([]any)
		for _, k := range required {
			if _, ok := m[k.(string)]; !ok {
				return false
			}
		}
		properties, _ := s["properties"].(map[string]any)
		for key, v := range m {
			if sub, defined := properties[key].(map[string]any); defined {
				if !validEventPayload(v, sub) {
					return false
				}
			} else if s["additionalProperties"] == false {
				return false
			}
		}
		return true
	}
	return false
}
