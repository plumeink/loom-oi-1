package ois

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// A controller instance needs an explicit policy and the principal needs
// simultaneous access to both the controller and device instances.
type ExecutionPolicy struct {
	InstanceRef        string   `yaml:"instance_ref" json:"instance_ref"`
	Start              string   `yaml:"start" json:"start"`
	Update             string   `yaml:"update" json:"update"`
	Status             string   `yaml:"status" json:"status"`
	Stop               string   `yaml:"stop" json:"stop"`
	SurfaceID          string   `yaml:"surface_id" json:"surface_id"`
	Actions            []string `yaml:"actions" json:"actions"`
	Keys               []string `yaml:"keys" json:"keys"`
	Buttons            []string `yaml:"buttons,omitempty" json:"buttons,omitempty"`
	MaxMove            int64    `yaml:"max_move,omitempty" json:"max_move,omitempty"`
	ObservationActions []string `yaml:"observation_actions" json:"observation_actions"`
	MaxObservations    int64    `yaml:"max_observations" json:"max_observations"`
	MaxDurationMS      int64    `yaml:"max_duration_ms" json:"max_duration_ms"`
	MaxSteps           int64    `yaml:"max_steps" json:"max_steps"`
	TTLMS              int64    `yaml:"ttl_ms" json:"ttl_ms"`
	AllowRemote        bool     `yaml:"allow_remote" json:"allow_remote"`
	ReleaseActions     []string `yaml:"release_actions,omitempty" json:"release_actions,omitempty"`
}

type execution struct {
	grant                                protocol.ExecutionGrant
	route                                protocol.ExecutionRoute
	controller, principal, credentialEnv string
	origin, device                       *connection
	stopped                              string
	releaseUntil                         time.Time
	startHash, updateHash                string
	release                              *executionRelease
}
type executionRelease struct {
	Steps     int64 `json:"steps"`
	Confirmed bool  `json:"confirmed"`
}
type executionReport struct {
	LocalCalls  int64 `json:"local_calls"`
	RemoteCalls int64 `json:"remote_calls"`
	Errors      int64 `json:"errors"`
}
type executionCall struct {
	Operation  string `json:"operation"`
	Generation int64  `json:"generation"`
	Intent     int64  `json:"intent"`
}
type executionKey struct{}

func (s *Server) validateExecutionPolicies() error {
	s.executions = map[string]*execution{}
	s.executionReports = map[string]executionReport{}
	for id, p := range s.cfg.ExecutionPolicies {
		seen := map[string]bool{}
		for _, name := range []string{p.Start, p.Update, p.Stop, p.Status} {
			if !validID(name) || seen[name] {
				return fmt.Errorf("invalid controller action in execution policy %q", id)
			}
			seen[name] = true
		}
		if !validID(id) || !validID(p.InstanceRef) || id == p.InstanceRef || p.SurfaceID == "" || len(p.Actions) == 0 || p.MaxSteps < 1 || p.MaxSteps > 1000000 ||
			p.MaxDurationMS < 1 || p.MaxDurationMS > 1000 || p.TTLMS < p.MaxDurationMS || p.TTLMS > 60000 ||
			p.MaxMove < 0 || p.MaxMove > 1024 || p.MaxObservations < 1 || p.MaxObservations > 1000000 || len(p.ObservationActions) == 0 {
			return fmt.Errorf("invalid execution policy for %q", id)
		}
		for _, action := range p.Actions {
			if !validID(action) {
				return fmt.Errorf("invalid execution member in %q", id)
			}
		}
		declared := map[string]bool{}
		for _, group := range [][]string{p.ObservationActions, p.ReleaseActions} {
			for _, action := range group {
				if !slices.Contains(p.Actions, action) || declared[action] {
					return fmt.Errorf("invalid observation or release member for execution policy %q", id)
				}
				declared[action] = true
			}
		}
		for _, button := range p.Buttons {
			if button != "left" && button != "middle" && button != "right" {
				return fmt.Errorf("invalid mouse button for execution policy %q", id)
			}
		}
	}
	return nil
}

func (s *Server) executionRouteLocked(ctl Source, p ExecutionPolicy, bearer string, secure bool, digest string) (protocol.ExecutionRoute, *connection, *protocol.Error) {
	svc, identity, err := s.authorizedBindingForGrantLocked(p.InstanceRef, bearer, secure, false, digest)
	deny := func(msg string) (protocol.ExecutionRoute, *connection, *protocol.Error) {
		return protocol.ExecutionRoute{}, nil, protocol.Err("FORBIDDEN", msg)
	}
	if err != nil || svc.Access.CredentialEnv == "" || s.state.Published[p.InstanceRef].Revision != "" {
		return deny("device requires a fixed authorized instance")
	}
	route := protocol.ExecutionRoute{Controller: ctl, ControllerWorkers: s.sourceAppLocked(ctl).WorkerIDs, InstanceRef: p.InstanceRef, Identity: identity, Targets: map[string]Source{}}
	if len(route.ControllerWorkers) == 0 {
		return deny("controller must have registered process workers")
	}
	var device Source
	for _, name := range p.Actions {
		var target Source
		for _, m := range svc.Actions {
			if m.Name == name {
				target = m.Source
				break
			}
		}
		info, ready := s.readyActionLocked(target)
		if !ready || info.Revision != "" || !s.localMemberLocked(p.InstanceRef, target) || target.Channel != ctl.Channel && !p.AllowRemote {
			return deny("target must be a ready fixed member within the allowed processing boundary")
		}
		if device.App != "" && (device.App != target.App || device.Channel != target.Channel) {
			return deny("an operation must have a single target instance")
		}
		device = target
		route.Targets[name] = target
	}
	route.Local = device.Channel == ctl.Channel
	route.ReleaseActions = p.ReleaseActions
	route.DeviceWorkers = s.sourceAppLocked(device).WorkerIDs
	peer := s.registeredLocked(device.Channel)
	if peer == nil || len(route.DeviceWorkers) == 0 {
		return deny("target must be a connected process Host")
	}
	return route, peer, nil
}
func executionInt(x any) int64 { n, _ := strconv.ParseInt(fmt.Sprint(x), 10, 64); return n }

func (s *Server) bindExecutionLocked(ctx context.Context, svc, name, bearer string, secure bool, credentialEnv string, src Source, frame *protocol.Frame) *protocol.Error {
	deny := func(msg string) *protocol.Error { return protocol.Err("FORBIDDEN", msg) }
	paired, _ := ctx.Value(relayGrantKey{}).(string)
	principal := secretDigest(bearer)
	if paired != "" {
		principal = paired
	}
	if call, ok := ctx.Value(executionKey{}).(executionCall); ok {
		x := s.executions[call.Operation]
		if s.native != nil {
			x = s.deviceExecutionLocked(ctx, call, principal, src)
		}
		if x != nil && x.grant.IntentRevision > call.Intent {
			return protocol.Err("INTENT_SUPERSEDED", "discarded before device dispatch")
		}
		if x == nil || x.principal != principal || x.grant.IntentRevision != call.Intent || x.grant.ControllerGeneration != call.Generation ||
			svc != x.grant.InstanceRef || x.route.Targets[name] != src || !s.executionMemberLocked(x, name) {
			return deny("operation or device binding changed")
		}
		route, g := x.route, x.grant
		route.Mode = "device"
		frame.ExecutionRoute = &route
		frame.Context.ExecutionGrant = &g
		return nil
	}
	p, ok := s.cfg.ExecutionPolicies[svc]
	if !ok || !slices.Contains([]string{p.Start, p.Status, p.Stop, p.Update}, name) {
		return nil
	}
	op, _ := frame.Input["operation_id"].(string)
	if op == "" || len(op) > 128 || strings.TrimSpace(op) != op || strings.ContainsAny(op, "/\x00") || (bearer == "" && paired == "") || credentialEnv == "" {
		return deny("authenticated controller and operation ID required")
	}
	x := s.executions[op]
	if x != nil && (x.controller != svc || x.principal != principal || x.route.Controller.Channel != src.Channel || x.route.Controller.App != src.App || x.origin != s.live[src.Channel]) {
		return deny("operation belongs to a different principal or binding")
	}
	raw, _ := json.Marshal(frame.Input)
	hash := secretDigest(string(raw))
	mode := "status"
	switch name {
	case p.Start:
		mode = "start"
		if x != nil {
			if x.startHash != hash || x.grant.IntentRevision != 1 || !s.executionValidLocked(x) {
				return deny("operation ID already consumed")
			}
			break
		}
		program, _ := frame.Input["program_id"].(string)
		rev, _ := frame.Input["revision"].(string)
		if program == "" || rev == "" || frame.Input["surface_id"] != p.SurfaceID || executionInt(frame.Input["intent_revision"]) != 1 {
			return deny("program, surface and initial intent required")
		}
		// Narrow both the route and grant before handing anything to the controller.
		// Neither an update nor a direct worker request can add an input later.
		readOnly, valid := frame.Input["read_only"].(bool)
		if _, present := frame.Input["read_only"]; present && !valid {
			return deny("invalid observation mode")
		}
		if readOnly {
			p.Actions = append(slices.Clone(p.ObservationActions), p.ReleaseActions...)
			p.Buttons, p.Keys, p.MaxMove = nil, nil, 0
		}
		route, peer, e := s.executionRouteLocked(src, p, bearer, secure, paired)
		if e != nil {
			return e
		}
		now := time.Now()
		route.ExpiresAtMS = now.UnixMilli() + p.TTLMS
		grant := protocol.ExecutionGrant{OperationID: op, ControllerGeneration: now.UnixMicro(), IntentRevision: 1, ExpiresAtMS: route.ExpiresAtMS,
			ProgramID: program, Revision: rev, SurfaceID: p.SurfaceID, InstanceRef: p.InstanceRef, Actions: p.Actions, Keys: p.Keys, MaxSteps: p.MaxSteps, MaxDurationMS: p.MaxDurationMS,
			ReadOnly: readOnly, ObservationActions: p.ObservationActions, MaxObservations: p.MaxObservations, Buttons: p.Buttons, MaxMove: p.MaxMove}
		if len(s.executions) >= 4096 {
			return deny("operation history capacity exceeded")
		}
		// Use the caller-specific grant selected during authorization. The catalog only holds the paired-only default.
		x = &execution{controller: svc, principal: principal, credentialEnv: credentialEnv, origin: s.live[src.Channel], device: peer, grant: grant, route: route, startHash: hash}
		x.releaseUntil = time.UnixMilli(grant.ExpiresAtMS).Add(2 * time.Second)
		if s.native != nil && !s.admitExecutionLocked(ctx, op, x) {
			return deny("operation already consumed or ownership unavailable")
		}
		s.executions[op] = x
		go s.watchExecution(op, x)
	case p.Stop:
		if x == nil {
			// A stop racing the initial admission fences this operation ID.
			if len(s.executions) < 4096 {
				x = &execution{controller: svc, principal: principal, origin: s.live[src.Channel], route: protocol.ExecutionRoute{Controller: src}, stopped: "stopped before admission"}
				if s.native != nil {
					s.admitExecutionLocked(ctx, op, x)
				}
				s.executions[op] = x
				s.expireExecution(op, x)
			}
			return deny("operation has not started")
		}
		mode = "stop"
		// Fence the grant before dispatch. Never wait for the program to answer
		// before signalling the device, even if the controller is blocked.
		s.fenceExecutionLocked(op, x, "stop requested")
	case p.Update:
		if x == nil || !s.executionValidLocked(x) {
			return deny("operation expired or revoked")
		}
		mode = "update"
		if x.updateHash != hash {
			requestID, _ := frame.Input["request_id"].(string)
			if executionInt(frame.Input["expected_intent_revision"]) != x.grant.IntentRevision || executionInt(frame.Input["intent_revision"]) != x.grant.IntentRevision+1 || strings.TrimSpace(requestID) == "" {
				return deny("stale intent revision")
			}
			if s.native != nil && !s.advanceExecutionLocked(ctx, x) {
				return deny("operation changed or stopped")
			}
			x.grant.IntentRevision++
			x.updateHash = hash
		}
	}
	if x == nil || x.grant.OperationID == "" {
		return deny("operation not found")
	}
	route, g := x.route, x.grant
	route.Mode = mode
	frame.ExecutionRoute = &route
	frame.Context.ExecutionGrant = &g
	return nil
}

func (s *Server) executionTokenLocked(x *execution) (string, string) {
	if _, ok := s.state.ConsumerGrants[x.principal]; ok {
		return "", x.principal
	}
	if b := os.Getenv(x.credentialEnv); b != "" && secretDigest(b) == x.principal {
		return b, ""
	}
	return "", ""
}
func (s *Server) executionValidLocked(x *execution) bool {
	return s.executionMemberLocked(x, "")
}
func (s *Server) executionMemberLocked(x *execution, member string) bool {
	if x.stopped != "" || x.grant.ExpiresAtMS <= time.Now().UnixMilli() {
		if !slices.Contains(x.route.ReleaseActions, member) || time.Now().After(x.releaseUntil) {
			return false
		}
	}
	if s.closed || s.draining || !s.currentPeerLocked(x.origin) || !s.currentPeerLocked(x.device) {
		return false
	}
	if s.native != nil && !s.liveGrantLocked(x, member) {
		return false
	}
	b, d := s.executionTokenLocked(x)
	if b == "" && d == "" {
		return false
	}
	for _, svc := range []string{x.controller, x.grant.InstanceRef} {
		service, identity, e := s.authorizedBindingForGrantLocked(svc, b, true, false, d)
		if e != nil || service.Access.CredentialEnv == "" || s.state.Published[svc].Revision != "" {
			return false
		}
		targets := x.route.Targets
		if svc == x.controller {
			targets = map[string]Source{s.cfg.ExecutionPolicies[svc].Start: x.route.Controller}
		} else if identity != x.route.Identity {
			return false
		}
		for name, src := range targets {
			a, ok := s.readyActionLocked(src)
			if !ok || a.Revision != "" || !slices.ContainsFunc(service.Actions, func(m BoundAction) bool { return m.Name == name && m.Source == src }) {
				return false
			}
			workers := x.route.DeviceWorkers
			if svc == x.controller {
				workers = x.route.ControllerWorkers
			}
			if !slices.Equal(s.sourceAppLocked(src).WorkerIDs, workers) {
				return false
			}
		}
	}
	return true
}

func (s *Server) watchExecution(op string, x *execution) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-x.origin.done:
		case <-x.device.done:
		case <-ticker.C:
			s.mu.RLock()
			valid := s.executionValidLocked(x)
			s.mu.RUnlock()
			if valid {
				continue
			}
		}
		s.stopExecution(op, x, "expired, disconnected or authorization changed")
		return
	}
}
func (s *Server) expireExecution(op string, x *execution) {
	time.AfterFunc(10*time.Minute, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.executions[op] == x {
			delete(s.executions, op)
			delete(s.executionReports, op)
		}
	})
}
func (s *Server) stopExecution(op string, x *execution, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fenceExecutionLocked(op, x, reason)
}
func (s *Server) fenceExecutionLocked(op string, x *execution, reason string) {
	if x.stopped != "" || s.executions[op] != x {
		return
	}
	x.stopped = reason
	if s.native != nil {
		s.stopSharedExecution(op, x.grant.ControllerGeneration, reason)
	}
	x.releaseUntil = time.Now().Add(2 * time.Second)
	generation := x.grant.ControllerGeneration
	s.expireExecution(op, x)
	// Never hold the state lock while writing to a potentially congested peer.
	for _, peer := range []*connection{x.origin, x.device} {
		if peer != nil && peer.ws != nil {
			go func() {
				if peer.send(protocol.Frame{Type: "revoke", OperationID: op, ControllerGeneration: generation}) != nil {
					peer.close()
				}
			}()
		}
		if x.origin == x.device {
			break
		}
	}
}

func (s *Server) authorizedExecution(r *http.Request) (string, *execution, executionReport) {
	op := r.PathValue("operation")
	x := s.executions[op]
	report := s.executionReports[op]
	if s.native != nil {
		x, report = s.sharedExecutionLocked(r.Context(), op)
	}
	if x == nil || x.principal != secretDigest(token(r)) {
		return op, nil, executionReport{}
	}
	if _, _, e := s.authorizedBindingLocked(x.controller, token(r), r.TLS != nil, false); e != nil {
		// Losing a controller withdraws its live instance immediately. The same
		// principal may still observe fencing and release of its own operation
		// while the explicit status grant remains valid. No invocation is allowed.
		if e.Code != "NOT_FOUND" || r.Method != http.MethodGet || !s.mayObserveWithdrawnController(r, x) {
			return op, nil, executionReport{}
		}
	}
	return op, x, report
}
func (s *Server) mayObserveWithdrawnController(r *http.Request, x *execution) bool {
	p, ok := s.cfg.ExecutionPolicies[x.controller]
	if !ok || p.InstanceRef != x.grant.InstanceRef || p.Start != x.route.Controller.Action {
		return false
	}
	for _, g := range s.cfg.InstanceGrants {
		if g.Channel != x.route.Controller.Channel || g.App != x.route.Controller.App || g.Access.CredentialEnv != x.credentialEnv || (!g.All && !slices.Contains(g.Actions, p.Status)) {
			continue
		}
		_, err := authorizeAccess(x.controller, g.Access, token(r), r.TLS != nil)
		return err == nil
	}
	return false
}
func (s *Server) executionStatus(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	op, x, report := s.authorizedExecution(r)
	if x == nil {
		s.mu.RUnlock()
		http.NotFound(w, r)
		return
	}
	doc := map[string]any{"operation_id": op, "active": s.executionValidLocked(x), "stopped": x.stopped, "grant": x.grant, "local": x.route.Local, "report": report}
	if x.release != nil {
		doc["fenced"], doc["release_confirmed"], doc["device_steps"] = true, x.release.Confirmed, x.release.Steps
	}
	s.mu.RUnlock()
	writeJSON(w, 200, doc)
}
func (s *Server) executionRevoke(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	op, x, _ := s.authorizedExecution(r)
	s.mu.RUnlock()
	if x == nil {
		http.NotFound(w, r)
		return
	}
	if s.native != nil {
		if !s.stopSharedExecution(op, x.grant.ControllerGeneration, "operator revoked") {
			w.WriteHeader(503)
			return
		}
		s.mu.RLock()
		local := s.executions[op]
		if local != nil && local.grant.ControllerGeneration == x.grant.ControllerGeneration {
			x = local
		}
		s.mu.RUnlock()
	}
	s.stopExecution(op, x, "operator revoked")
	writeJSON(w, 202, map[string]any{"operation_id": op, "revoked": true})
}

func (c *connection) executionRequest(ctx context.Context, f protocol.Frame) outcome {
	s := c.s
	s.mu.Lock()
	x := s.executions[f.OperationID]
	deny := func() outcome {
		s.mu.Unlock()
		return outcome{err: protocol.Err("FORBIDDEN", "inactive operation or invalid target")}
	}
	if x == nil || f.ControllerGeneration != x.grant.ControllerGeneration {
		return deny()
	}
	// Only the registered device Host can attest release. These receipts also
	// close a grant after autonomous completion, before the next policy tick.
	if f.Type == "execution_report" && f.Payload["fenced"] == true {
		number, _ := f.Payload["device_steps"].(json.Number)
		steps, err := number.Int64()
		confirmed, known := f.Payload["release_confirmed"].(bool)
		if c != x.device || !slices.Contains(x.route.DeviceWorkers, f.WorkerID) ||
			!slices.ContainsFunc(x.route.ReleaseActions, func(name string) bool {
				src := x.route.Targets[name]
				return src.Channel == c.channel && src.App == f.App && src.Action == f.Action
			}) || err != nil || !known || steps < 0 || steps > x.grant.MaxSteps {
			return deny()
		}
		if x.release != nil && (x.release.Steps != steps || x.release.Confirmed && !confirmed) {
			return deny()
		}
		x.release = &executionRelease{Steps: steps, Confirmed: confirmed}
		saved := s.native == nil || s.saveExecutionObservationLocked(x, executionReport{}, true)
		s.fenceExecutionLocked(f.OperationID, x, "device fenced")
		s.mu.Unlock()
		if !saved {
			return outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "release receipt storage unconfirmed")}
		}
		return outcome{result: json.RawMessage("true")}
	}
	if x.origin != c || f.App != x.route.Controller.App || !slices.Contains(x.route.ControllerWorkers, f.WorkerID) {
		return deny()
	}
	if f.Type == "execution_report" {
		next := executionReport{LocalCalls: executionInt(f.Payload["local_calls"]), RemoteCalls: executionInt(f.Payload["remote_calls"]), Errors: executionInt(f.Payload["errors"])}
		old := s.executionReports[f.OperationID]
		if next.LocalCalls >= old.LocalCalls && next.RemoteCalls >= old.RemoteCalls && next.Errors >= old.Errors {
			if s.native != nil && !s.saveExecutionObservationLocked(x, next, false) {
				s.mu.Unlock()
				return outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "progress storage unconfirmed")}
			}
			s.executionReports[f.OperationID] = next
		}
		s.mu.Unlock()
		return outcome{result: json.RawMessage("true")}
	}
	src, ok := x.route.Targets[f.Action]
	if executionInt(f.Input["intent_revision"]) < x.grant.IntentRevision {
		s.mu.Unlock()
		return outcome{err: protocol.Err("INTENT_SUPERSEDED", "discarded before device dispatch")}
	}
	if !ok || x.route.Local || f.Target != "instance" || f.InstanceRef != x.grant.InstanceRef || f.ExpectedSource != nil && *f.ExpectedSource != src || !s.executionMemberLocked(x, f.Action) {
		return deny()
	}
	b, d := s.executionTokenLocked(x)
	call := executionCall{f.OperationID, x.grant.ControllerGeneration, x.grant.IntentRevision}
	s.mu.Unlock()
	ctx = context.WithValue(ctx, executionKey{}, call)
	if d != "" {
		ctx = context.WithValue(ctx, relayGrantKey{}, d)
	}
	_, result := s.invoke(ctx, f.InstanceRef, f.Action, f.Input, b, true, "", &src, f.ChildID, "")
	return result
}
