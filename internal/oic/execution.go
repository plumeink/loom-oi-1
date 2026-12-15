package oic

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// A store belongs to exactly one authenticated session, never a Host ID.
// No route or permission is inherited on a reconnect.
type executionStore struct {
	mu      sync.Mutex
	closed  bool
	ops     map[string]*localExecution
	stopped map[string]int64
}
type localExecution struct {
	grant                        protocol.ExecutionGrant
	route                        protocol.ExecutionRoute
	controller, device           *worker
	done                         chan struct{}
	deadline                     time.Time
	releaseUntil                 time.Time
	calls, local, remote, failed atomic.Int64
	graceCalls                   atomic.Int64
}
type workerPin struct{}

func (s *executionStore) close() {
	s.mu.Lock()
	s.closed = true
	var ids []protocol.Frame
	for id, x := range s.ops {
		ids = append(ids, protocol.Frame{OperationID: id, ControllerGeneration: x.grant.ControllerGeneration})
	}
	s.mu.Unlock()
	for _, f := range ids {
		s.revoke(f)
	}
}
func (s *executionStore) revoke(f protocol.Frame) {
	s.mu.Lock()
	if s.stopped == nil {
		s.stopped = map[string]int64{}
	}
	if previous, ok := s.stopped[f.OperationID]; ok && previous >= f.ControllerGeneration {
		s.mu.Unlock()
		return
	}
	s.stopped[f.OperationID] = f.ControllerGeneration
	// A grant never lives more than a minute. Keep a fence long enough to
	// reject delayed starts, but don't leak operation IDs on a long-lived link.
	time.AfterFunc(10*time.Minute, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.stopped[f.OperationID] == f.ControllerGeneration {
			delete(s.stopped, f.OperationID)
		}
	})
	x := s.ops[f.OperationID]
	if x == nil || x.grant.ControllerGeneration != f.ControllerGeneration {
		s.mu.Unlock()
		return
	}
	x.releaseUntil = time.Now().Add(2 * time.Second)
	time.AfterFunc(2*time.Second, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.ops[f.OperationID] == x {
			delete(s.ops, f.OperationID)
		}
	})
	close(x.done)
	peers := []*worker{x.controller, x.device}
	s.mu.Unlock()
	for _, w := range peers {
		if w != nil {
			go func() {
				_ = w.send(protocol.Frame{Type: "revoke", OperationID: f.OperationID, ControllerGeneration: f.ControllerGeneration})
			}()
		}
	}
}
func (h *Host) pinnedWorker(p *connection, app, action string, ids []string) *worker {
	h.mu.RLock()
	defer h.mu.RUnlock()
	a := h.apps[app]
	if a == nil || !p.profile.allows(app, action) || h.peers[p.profile.Name] != p || p.confirmed[app] != (appSnapshot{a, a.publication}) {
		return nil
	}
	w := a.workers[a.spec.actionRuntime[action]]
	if w == nil || !w.alive.Load() || !slices.Contains(ids, w.identity) {
		return nil
	}
	return w
}

func (h *Host) installGrant(p *connection, f protocol.Frame) (*worker, *protocol.Error) {
	r, g := f.ExecutionRoute, f.Context.ExecutionGrant
	deny := func() (*worker, *protocol.Error) {
		return nil, protocol.Err("FORBIDDEN", "inactive or stale execution binding")
	}
	if r == nil || g == nil || g.OperationID == "" || g.ControllerGeneration < 1 || g.Service != r.Service || g.IntentRevision < 1 || r.ExpiresAtMS != g.ExpiresAtMS {
		return deny()
	}
	ctl := r.Mode != "device"
	var program, device *worker
	if ctl {
		if f.App != r.Controller.App {
			return deny()
		}
		program = h.pinnedWorker(p, f.App, f.Action, r.ControllerWorkers)
		if program == nil {
			return deny()
		}
		if r.Mode == "status" || r.Mode == "stop" {
			return program, nil
		}
	}
	if !ctl || r.Local {
		for _, src := range r.Targets {
			w := h.pinnedWorker(p, src.App, src.Action, r.DeviceWorkers)
			if w == nil || device != nil && device != w {
				return deny()
			}
			device = w
		}
		if device == nil {
			return deny()
		}
	}
	if !ctl && !slices.ContainsFunc(g.Actions, func(name string) bool {
		src := r.Targets[name]
		return src.App == f.App && src.Action == f.Action
	}) {
		return deny()
	}
	ttl := time.Until(time.UnixMilli(g.ExpiresAtMS))
	release := !ctl && slices.ContainsFunc(r.ReleaseActions, func(name string) bool { src := r.Targets[name]; return src.App == f.App && src.Action == f.Action })
	if ttl <= 0 && !release || ttl > 61*time.Second {
		return deny()
	}
	s := &p.executions
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.stopped[g.OperationID] != 0 && !release {
		return deny()
	}
	if s.ops == nil {
		s.ops = map[string]*localExecution{}
	}
	x := s.ops[g.OperationID]
	if x == nil {
		if r.Mode == "update" || !ctl && r.Local || len(s.ops) >= 512 || ttl <= 0 || s.stopped[g.OperationID] != 0 {
			return deny()
		}
		x = &localExecution{grant: *g, route: *r, controller: program, device: device, done: make(chan struct{}), deadline: time.Now().Add(ttl)}
		x.releaseUntil = x.deadline.Add(2 * time.Second)
		s.ops[g.OperationID] = x
		revoke := protocol.Frame{OperationID: g.OperationID, ControllerGeneration: g.ControllerGeneration}
		time.AfterFunc(ttl, func() { s.revoke(revoke) })
		if ctl {
			go p.reportExecution(x, revoke)
		}
	} else {
		if x.grant.ControllerGeneration != g.ControllerGeneration || x.grant.IntentRevision > g.IntentRevision || x.grant.ExpiresAtMS != g.ExpiresAtMS ||
			x.grant.ProgramID != g.ProgramID || x.grant.Revision != g.Revision || ctl && program != x.controller || device != x.device || time.Now().After(x.deadline) && !release {
			return deny()
		}
		if ctl && g.IntentRevision != x.grant.IntentRevision && r.Mode != "update" {
			return deny()
		}
		x.grant.IntentRevision = g.IntentRevision
	}
	if ctl {
		return program, nil
	}
	return device, nil
}

func (p *connection) reportExecution(x *localExecution, id protocol.Frame) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	var prior int64
	for {
		final := false
		select {
		case <-p.Done():
			return
		case <-x.done:
			final = true
		case <-x.controller.done:
			p.executions.revoke(id)
			final = true
		case <-ticker.C:
		}
		n := x.local.Load() + x.remote.Load()
		if n != prior || final {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_, err := p.Request(ctx, protocol.Frame{Type: "execution_report", OperationID: id.OperationID, ControllerGeneration: id.ControllerGeneration,
				App: x.route.Controller.App, WorkerID: x.controller.identity, Payload: map[string]any{"local_calls": x.local.Load(), "remote_calls": x.remote.Load(), "errors": x.failed.Load()}})
			cancel()
			if err == nil {
				prior = n
			}
		}
		if final {
			return
		}
	}
}

func (p *connection) controls(w *worker, op string) bool {
	p.executions.mu.Lock()
	defer p.executions.mu.Unlock()
	x := p.executions.ops[op]
	return x != nil && x.controller == w
}
func integer(x any) int64 {
	if v, ok := x.(float64); ok {
		if float64(int64(v)) == v {
			return int64(v)
		}
		return 0
	}
	n, _ := strconv.ParseInt(fmt.Sprint(x), 10, 64)
	return n
}
func (h *Host) executionRequest(ctx context.Context, p *connection, w *worker, f protocol.Frame, sent func()) protocol.Frame {
	deny := func() protocol.Frame {
		return workerError(f.CallID, "FORBIDDEN", "operation target, intent, budget or worker grant is invalid")
	}
	s := &p.executions
	s.mu.Lock()
	x := s.ops[f.OperationID]
	if x == nil || x.controller != w || s.closed {
		s.mu.Unlock()
		return deny()
	}
	g, r := x.grant, x.route
	release := slices.Contains(r.ReleaseActions, f.Action)
	deadline := x.deadline
	if s.stopped[f.OperationID] != 0 || time.Now().After(x.deadline) {
		if !release || time.Now().After(x.releaseUntil) || x.graceCalls.Add(1) > 8 {
			s.mu.Unlock()
			return deny()
		}
		deadline = x.releaseUntil
	}
	s.mu.Unlock()
	if release && len(f.Input) != 4 {
		return deny()
	}
	target, ok := r.Targets[f.Action]
	if !ok || f.Target != "service" || f.ParentCallID != "" || f.Service != g.Service || !slices.Contains(g.Actions, f.Action) ||
		f.ExpectedSource != nil && *f.ExpectedSource != target || f.ExpectedRevision != "" || f.Input["operation_id"] != g.OperationID ||
		f.Input["surface_id"] != g.SurfaceID || integer(f.Input["intent_revision"]) != g.IntentRevision || integer(f.Input["controller_generation"]) != g.ControllerGeneration {
		return deny()
	}
	if n := integer(f.Input["step_seq"]); n > g.MaxSteps || n < 0 {
		return deny()
	}
	if ms := integer(f.Input["duration_ms"]); ms > g.MaxDurationMS || ms < 0 {
		return deny()
	}
	if raw, present := f.Input["keys"]; present {
		keys, ok := raw.([]any)
		if !ok {
			return deny()
		}
		for _, key := range keys {
			k, ok := key.(string)
			if !ok || !slices.Contains(g.Keys, k) {
				return deny()
			}
		}
	}
	// Regular steps consume multiple calls (observe, input, inspect). A hard
	// ceiling prevents an untrusted loop bypassing the step cap with reads.
	if deadline == x.deadline && x.calls.Add(1) > 4*g.MaxSteps+16 {
		return deny()
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	go func() {
		if release {
			return
		}
		select {
		case <-x.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	if sent != nil {
		sent()
	}
	if r.Local {
		r.Mode = "device"
		request := protocol.Frame{Type: "invoke", CallID: protocol.ID("local_"), App: target.App, Action: target.Action, Input: f.Input, ExecutionRoute: &r,
			Context: protocol.Context{AccessIdentity: r.Identity, VMCPID: g.Service, ExecutionGrant: &g, IdempotencyKey: hashValue([]string{g.OperationID, f.CallID})}}
		reply := h.receiveInvoke(ctx, p, request)
		reply.CallID = f.CallID
		x.local.Add(1)
		if reply.Error != nil {
			x.failed.Add(1)
		}
		return reply
	}
	f.ControllerGeneration = g.ControllerGeneration
	f.ExpectedSource = &target
	f.ChildID = f.CallID
	reply, err := p.Request(ctx, f)
	x.remote.Add(1)
	if err != nil {
		x.failed.Add(1)
		if reply.Error != nil {
			return protocol.Frame{Type: "error", CallID: f.CallID, Error: reply.Error}
		}
		return workerError(f.CallID, "CALL_RESULT_UNKNOWN", "operation channel unavailable")
	}
	return protocol.Frame{Type: "result", CallID: f.CallID, Result: reply.Result, ResultFormat: reply.ResultFormat}
}
