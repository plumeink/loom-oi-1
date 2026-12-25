package oic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Only the authenticated local CLI can initiate these operations. The OIS
// scopes every operation to its own channel's app_consumers.oic principal.
// There is no fallback to a different OIS or a more privileged credential.
func (h *Host) consumer(ctx context.Context, verb string, in map[string]any) (map[string]any, error) {
	profile, err := h.Config().profile(str(in, "connection"))
	if err != nil {
		return nil, err
	}
	h.mu.RLock()
	p := h.peers[profile.Name]
	online := p != nil && p.confirmed != nil
	h.mu.RUnlock()
	if !online {
		return nil, protocol.Err("CHANNEL_UNAVAILABLE", "selected OIS is offline or not registered")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	ref := str(in, "ref")
	switch verb {
	case "catalog", "describe", "search", "call", "listen":
		catalog, err := p.cliRequest(ctx, protocol.Frame{Type: "catalog"})
		if err != nil {
			return nil, err
		}
		if verb == "catalog" {
			return catalogPage(catalog, in)
		}
		if ref == "" {
			return nil, errors.New("missing instance or member reference")
		}
		if verb == "search" {
			var result []any
			rows, _ := catalog["instances"].([]any)
			for _, row := range rows {
				data, _ := json.Marshal(row)
				if strings.Contains(strings.ToLower(string(data)), strings.ToLower(ref)) {
					result = append(result, row)
				}
			}
			if result == nil {
				result = []any{}
			}
			catalog["instances"] = result
			return catalogPage(catalog, in)
		}
		kind := "actions"
		if verb == "listen" {
			kind = "events"
		}
		svc, member, err := resolveReference(catalog, ref, kind, verb == "describe")
		if err != nil {
			return nil, err
		}
		if verb == "describe" {
			if member == nil {
				return svc, nil
			}
			return map[string]any{"instance_ref": instanceRef(svc), "revision": svc["revision"], "member": member}, nil
		}
		if verb == "listen" {
			return p.openListener(ctx, instanceRef(svc), str(member, "name"))
		}
		src, _ := member["source"].(map[string]any)
		source := &protocol.Source{Channel: str(src, "channel"), App: str(src, "app"), Action: str(src, "action")}
		if source.Channel == "" || source.App == "" || source.Action == "" {
			return nil, errors.New("catalog did not provide a fixed Action source")
		}
		args, _ := in["arguments"].(map[string]any)
		id := str(in, "request_id")
		if id == "" {
			id = protocol.ID("req_")
		}
		if len(id) > 200 || strings.ContainsAny(id, "\r\n\t ") {
			return nil, errors.New("invalid request id")
		}
		result, err := p.cliRequest(ctx, protocol.Frame{Type: "request", Target: "instance", InstanceRef: instanceRef(svc), Action: str(member, "name"), ExpectedSource: source, ExpectedRevision: str(svc, "revision"), ChildID: id, Input: args})
		if err != nil {
			return nil, fmt.Errorf("request %s: %w", id, err)
		}
		return map[string]any{"request_id": id, "result": result}, nil
	case "request", "cancel":
		if ref == "" {
			return nil, errors.New("request ID required")
		}
		op := "request_status"
		if verb == "cancel" {
			op = "request_cancel"
		}
		return p.cliRequest(ctx, protocol.Frame{Type: op, ChildID: ref})
	case "subscriptions":
		return p.cliRequest(ctx, protocol.Frame{Type: "subscriptions"})
	case "subscribe":
		definition, ok := in["definition"].(map[string]any)
		if !ok {
			return nil, errors.New("subscription definition required")
		}
		return p.cliRequest(ctx, protocol.Frame{Type: "subscribe_action", Input: definition})
	case "unsubscribe":
		return p.cliRequest(ctx, protocol.Frame{Type: "unsubscribe_action", SubscriptionID: ref})
	case "next", "close":
		x, ok := p.listeners.Load(ref)
		if !ok {
			return nil, errors.New("listener expired")
		}
		l := x.(*cliListener)
		if verb == "close" {
			return p.closeListener(ctx, ref, l)
		}
		l.last.Store(time.Now().Unix())
		select {
		case event := <-l.queue:
			return map[string]any{"event": event}, nil
		case <-time.After(time.Second):
			return map[string]any{"active": true}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-p.Done():
			return nil, errors.New("connection closed")
		}
	}
	return nil, errors.New("unknown consumer operation")
}

func catalogPage(catalog, in map[string]any) (map[string]any, error) {
	if str(in, "limit") == "" && str(in, "cursor") == "" {
		return catalog, nil
	}
	limit := 100
	if raw := str(in, "limit"); raw != "" {
		n, e := strconv.Atoi(raw)
		if e != nil || n < 1 || n > 100 {
			return nil, errors.New("invalid limit")
		}
		limit = n
	}
	rows, _ := catalog["instances"].([]any)
	revision := hashValue([]any{catalog, str(in, "ref")})
	start := 0
	if cur := str(in, "cursor"); cur != "" {
		rev, off, ok := strings.Cut(cur, ".")
		pos, e := strconv.Atoi(off)
		if !ok || e != nil || rev != revision || pos < 0 || pos >= len(rows) {
			return nil, errors.New("catalog changed or cursor invalid; list catalog again")
		}
		start = pos
	}
	end := min(len(rows), start+limit)
	if end < len(rows) {
		catalog["next_cursor"] = revision + "." + strconv.Itoa(end)
	}
	catalog["instances"] = rows[start:end]
	return catalog, nil
}

func instanceRef(s map[string]any) string {
	for _, key := range []string{"id", "instance_ref", "name"} {
		if v := str(s, key); v != "" {
			return v
		}
	}
	return ""
}

// Resolve dotted names only against the authorized directory. An explicit
// service/action pair also works when either identifier contains a dot.
func resolveReference(catalog map[string]any, ref, kind string, allowService bool) (svc, member map[string]any, err error) {
	rows, _ := catalog["instances"].([]any)
	var matches []string
	for _, row := range rows {
		s, _ := row.(map[string]any)
		id := instanceRef(s)
		if id == "" {
			continue
		}
		if allowService && ref == id {
			matches = append(matches, id)
			svc, member = s, nil
		}
		items, _ := s[kind].([]any)
		for _, item := range items {
			m, _ := item.(map[string]any)
			if name, ok := item.(string); ok {
				m = map[string]any{"name": name}
			}
			name := str(m, "name")
			if name != "" && (ref == id+"."+name || ref == id+"/"+name) {
				matches = append(matches, id+"/"+name)
				svc, member = s, m
			}
		}
	}
	if len(matches) == 0 {
		return nil, nil, errors.New("instance or member is not visible on this connection")
	}
	if len(matches) > 1 {
		return nil, nil, fmt.Errorf("ambiguous reference, choose one of %s", strings.Join(matches, ", "))
	}
	return
}

func (p *connection) cliRequest(ctx context.Context, f protocol.Frame) (map[string]any, error) {
	f.App = "oic"
	r, e := p.Request(ctx, f)
	if e != nil {
		return nil, e
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(r.Result))
	dec.UseNumber()
	if e := dec.Decode(&v); e != nil {
		return nil, protocol.Err("CALL_RESULT_UNKNOWN", "invalid OIS result")
	}
	if obj, ok := v.(map[string]any); ok {
		return obj, nil
	}
	return map[string]any{"value": v}, nil
}

type cliListener struct {
	last         atomic.Int64
	subscription string
	queue        chan protocol.Frame
}

func (p *connection) openListener(ctx context.Context, service, event string) (map[string]any, error) {
	id := protocol.ID("listen_")
	l := &cliListener{queue: make(chan protocol.Frame, 64)}
	l.last.Store(time.Now().Unix())
	p.listeners.Store(id, l)
	result, e := p.cliRequest(ctx, protocol.Frame{Type: "subscribe", InstanceRef: service, Event: event, WorkerID: id})
	if e != nil || str(result, "subscription_id") == "" {
		p.listeners.Delete(id)
		if e == nil {
			e = errors.New("missing subscription acknowledgement")
		}
		return nil, e
	}
	l.subscription = str(result, "subscription_id")
	// Unexpected client termination must not leave a permanent subscription.
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-p.Done():
				return
			case now := <-ticker.C:
				if _, ok := p.listeners.Load(id); !ok {
					return
				}
				if now.Unix()-l.last.Load() > 30 {
					clean, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					_, _ = p.closeListener(clean, id, l)
					return
				}
			}
		}
	}()
	result["listener_id"] = id
	return result, nil
}
func (p *connection) closeListener(ctx context.Context, id string, l *cliListener) (map[string]any, error) {
	if !p.listeners.CompareAndDelete(id, l) {
		return nil, errors.New("listener no longer active")
	}
	return p.cliRequest(ctx, protocol.Frame{Type: "unsubscribe", WorkerID: id, SubscriptionID: l.subscription})
}
func (p *connection) deliverLocalEvent(f protocol.Frame) protocol.Frame {
	v, ok := p.listeners.Load(f.WorkerID)
	if !ok {
		return workerError(f.CallID, "APP_UNAVAILABLE", "local listener is gone")
	}
	select {
	case v.(*cliListener).queue <- f:
		return protocol.ResultFrame(f.CallID, map[string]any{"received": true})
	default:
		return workerError(f.CallID, "CAPACITY_EXCEEDED", "listener queue is full")
	}
}
