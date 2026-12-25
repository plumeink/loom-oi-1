package ois

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"time"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-core/wire"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type nativeParent struct {
	ctx                      context.Context
	peer, request, principal string
	deadline                 time.Time
}

func parentFrom(ctx context.Context) *nativeParent {
	w, ok := ctx.Value(nativeCommandKey{}).(storage.Work)
	if !ok || w.Command.Type != "oi.invoke" || w.Command.Deadline == nil {
		return nil
	}
	return &nativeParent{ctx: ctx, peer: w.Command.From, request: w.Command.RequestID, principal: w.Principal, deadline: *w.Command.Deadline}
}

// The WebSocket reader must keep handling parent results and heartbeats while
// a child invocation waits for a receipt (including on this same channel).
func (c *connection) handleActive(f protocol.Frame) bool {
	if f.CallID == "" || len(f.CallID) > 200 {
		return false
	}
	c.activeMu.Lock()
	if c.active >= 64 {
		c.activeMu.Unlock()
		return c.send(protocol.Frame{Type: "request_result", CallID: f.CallID, Error: protocol.Err("CAPACITY_EXCEEDED", "too many outstanding requests")}) == nil
	}
	c.active++
	c.activeMu.Unlock()
	c.tasks.Add(1)
	go func() {
		defer c.tasks.Done()
		defer func() { c.activeMu.Lock(); c.active--; c.activeMu.Unlock() }()
		ctx, cancel := context.WithTimeout(context.Background(), duration(c.s.cfg.Server.RequestTimeoutMS))
		defer cancel()
		go func() {
			select {
			case <-c.done:
				cancel()
			case <-ctx.Done():
			}
		}()
		res := c.activeRequest(ctx, f)
		if err := c.send(protocol.Frame{Type: "request_result", CallID: f.CallID, Result: res.result, ResultFormat: res.resultFormat, Error: res.err, ExecutionRoute: res.route}); err != nil {
			c.close()
		}
	}()
	return true
}

func (c *connection) activeRequest(ctx context.Context, f protocol.Frame) outcome {
	s := c.s
	deny := func(msg string) outcome { return outcome{err: protocol.Err("FORBIDDEN", msg)} }
	s.mu.Lock()
	if s.native != nil {
		if err := s.refreshSharedLocked(ctx); err != nil {
			s.mu.Unlock()
			return outcome{err: protocol.Err("UNAVAILABLE", "cannot confirm current authorization")}
		}
	}
	parent := s.pending[f.ParentCallID]
	if s.closed || (s.draining && parent == nil) {
		s.mu.Unlock()
		return outcome{err: protocol.Err("UNAVAILABLE", "server is closing")}
	}
	cfg := s.state.Channels[c.channel]
	active := s.live[c.channel] == c && c.registered && cfg.ExpectedHostID == c.hostID
	var sourceApp protocol.AppInfo
	for _, a := range s.snapshots[c.channel].Apps {
		if a.App == f.App {
			sourceApp = a
			break
		}
	}
	s.mu.Unlock()
	if !active {
		return deny("inactive source App")
	}
	if err := s.checkDispatch(ctx, c); err != nil {
		return outcome{err: err}
	}
	if f.Target == "registry" {
		return c.deviceRegistryRequest(ctx, f)
	}
	if (f.App != "oic" && sourceApp.App == "") || (f.App == "oic" && (len(cfg.AppConsumers["oic"].Instances) == 0 || f.Type == "publish" || f.ParentCallID != "")) {
		return deny("inactive source App")
	}
	if f.ParentCallID != "" && (parent == nil || parent.conn != c || parent.source.App != f.App) {
		return deny("invalid parent call")
	}
	if f.Type == "execution_report" || f.OperationID != "" {
		if f.ParentCallID != "" || f.Type != "request" && f.Type != "execution_report" {
			return deny("invalid execution scope")
		}
		return c.executionRequest(ctx, f)
	}
	if f.Type == "publish" {
		return c.publish(ctx, sourceApp, f)
	}
	if f.Type == "subscribe" || f.Type == "unsubscribe" {
		return c.changeSubscription(f)
	}
	switch f.Type {
	case "catalog":
		return c.appCatalog(f)
	case "request_status", "request_cancel":
		return c.activeStatus(ctx, f)
	case "subscriptions", "subscribe_action", "unsubscribe_action":
		return c.actionSubscription(f)
	}
	if f.Type != "request" {
		return deny("event operation not granted")
	}
	if f.Input == nil {
		f.Input = map[string]any{}
	}
	if f.Action == "" || f.ChildID == "" || len(f.ChildID) > 200 {
		return deny("missing action or invalid child ID")
	}
	switch f.Target {
	case "caller":
		if parent == nil || parent.native == nil || !slices.Contains(cfg.DelegateActions, parent.source.App+"."+parent.source.Action) {
			return deny("caller delegation not granted")
		}
		up := parent.native
		token := os.Getenv(s.cfg.Core.Peers[up.peer].ConsumerTokenEnv)
		if token == "" || up.ctx.Err() != nil || secretDigest(token) != up.principal || !time.Now().Before(up.deadline) {
			return deny("parent expired or revoked")
		}
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		stopCancel := context.AfterFunc(up.ctx, cancel)
		defer stopCancel()
		if dir, _ := up.ctx.Value(localDirectoryKey{}).(*localDirectory); dir != nil {
			if !dir.tools[f.Action] {
				return outcome{err: protocol.Err("TOOL_NOT_IN_DIRECTORY", "tool is absent from the delegated directory")}
			}
			if binding, ok := dir.bindings[f.Action]; ok && !binding.forward(f.Input) {
				return dir.invoke(child, s, up, token, binding, f)
			}
		}
		body, err := json.Marshal(map[string]any{"parent_request_id": up.request, "child_id": f.ChildID, "action": f.Action, "arguments": f.Input})
		if err != nil {
			return deny("invalid child input")
		}
		id := "sub_" + storage.Digest(up.peer, up.request, f.ChildID)
		e := wire.Envelope{V: 1, Realm: s.cfg.Core.Realm, From: s.cfg.Core.Endpoint, To: up.peer, Kind: "command", Type: "oi.delegate", SchemaVersion: 1, MessageID: protocol.ID("msg_"), RequestID: id, CreatedAt: time.Now().UTC(), Deadline: &up.deadline, Payload: body}
		_, result := s.sendSDK(child, e)
		return result
	case "instance":
		consumer := cfg.AppConsumers[f.App]
		bearer := consumer.token(f.InstanceRef)
		if bearer == "" || !slices.Contains(consumer.Instances, f.InstanceRef) {
			return deny("App cannot consume that instance")
		}
		if s.native != nil && f.App == "oic" {
			return c.activeCall(ctx, f, consumer, bearer)
		}
		_, result := s.invoke(ctx, f.InstanceRef, f.Action, f.Input, bearer, true, "", f.ExpectedSource, storage.Digest(c.channel, f.App, f.ParentCallID, f.ChildID), f.ExpectedRevision)
		if result.err == nil && slices.Contains(consumer.LocalActions, f.InstanceRef+"/"+f.Action) {
			result.route = c.localRoute(f, bearer)
		}
		return result
	}
	return deny("invalid request target")
}
