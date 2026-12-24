package oic

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func waitsForRegistration(f protocol.Frame) bool {
	if f.OperationID != "" {
		return false
	}
	return f.ParentCallID == "" && (f.Type == "subscribe" || f.Type == "unsubscribe" ||
		f.Type == "catalog" || f.Type == "publish" || f.Type == "request" && f.Target == "instance")
}

// Called in stdout order after taking one of the worker's 64 active slots.
// Serialize only writes on the same link. Reading worker output, local APIs,
// parent-scoped calls and waiting for results must all remain concurrent.
func (w *worker) queueRequest(f protocol.Frame) func() protocol.Frame {
	ctx, cancel := context.WithTimeout(w.host.ctx, time.Minute)
	var before chan struct{}
	var sent func()
	if waitsForRegistration(f) {
		if profile, err := w.host.Config().profile(f.Connection); err == nil && !profile.Paused {
			f.Connection = profile.Name
			next := make(chan struct{})
			w.mu.Lock()
			if w.upstream == nil {
				w.upstream = make(map[string]chan struct{})
			}
			before, w.upstream[profile.Name] = w.upstream[profile.Name], next
			w.mu.Unlock()
			sent = sync.OnceFunc(func() {
				w.mu.Lock()
				if w.upstream[profile.Name] == next {
					delete(w.upstream, profile.Name)
				}
				close(next)
				w.mu.Unlock()
			})
		}
	}
	return func() protocol.Frame {
		defer cancel()
		if sent != nil {
			defer sent()
		}
		if before != nil {
			select {
			case <-before:
			case <-w.done:
				return workerError(f.CallID, "FORBIDDEN", "inactive App")
			case <-ctx.Done():
				return workerError(f.CallID, "CHANNEL_UNAVAILABLE", "App registration unavailable")
			}
		}
		return w.host.handleWorkerRequest(ctx, w, f, sent)
	}
}

// Worker-supplied identity, channel and credentials are never forwarded. This
// lookup also excludes processes left behind by an unload or replacement.
func (h *Host) handleWorkerRequest(ctx context.Context, w *worker, f protocol.Frame, sent func()) protocol.Frame {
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
		// ready precedes publication, and a restored App can start before
		// the first connection. Never replay a request once sent.
		if waitsForRegistration(f) && h.awaitingRegistrationLocked(app, f.Connection) {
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
	if f.OperationID != "" && f.Connection == "" {
		for _, p := range h.peers {
			if p.controls(w, f.OperationID) {
				if peer != nil && peer != p {
					h.mu.RUnlock()
					return workerError(f.CallID, "FORBIDDEN", "ambiguous operation binding")
				}
				peer = p
			}
		}
	}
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
	f.ExecutionRoute = nil
	f.ControllerGeneration = 0
	if f.OperationID != "" {
		if peer == nil || f.Type != "request" {
			return workerError(id, "FORBIDDEN", "missing execution binding")
		}
		return h.executionRequest(ctx, peer, w, f, sent)
	}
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
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-w.done:
			cancel()
		case <-done:
			cancel()
		case <-ctx.Done():
		}
	}()
	if reply, handled := h.tryLocal(ctx, peer, w, f, sent); handled {
		return reply
	}
	reply, err := peer.RequestWithDispatch(ctx, f, sent)
	if err != nil {
		if reply.Error != nil {
			return protocol.Frame{Type: "error", CallID: id, Error: reply.Error}
		}
		return workerError(id, "CALL_RESULT_UNKNOWN", "connection lost or call expired")
	}
	if reply.ExecutionRoute != nil {
		peer.cacheRoute(w, f, reply.ExecutionRoute)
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
