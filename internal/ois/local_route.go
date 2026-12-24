package ois

import (
	"slices"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// A successful normal call can carry a bounded permission for repeated
// independent calls. Parent delegations and managed bindings do not qualify.
func (c *connection) localRoute(f protocol.Frame, bearer string) *protocol.ExecutionRoute {
	if f.App == "oic" || f.ParentCallID != "" || f.ExpectedRevision != "" || f.WorkerID == "" || f.OperationID != "" {
		return nil
	}
	s := c.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.live[c.channel] != c || s.draining || s.closed {
		return nil
	}
	consumer := s.state.Channels[c.channel].AppConsumers[f.App]
	if consumer.token(f.InstanceRef) != bearer || !slices.Contains(consumer.Instances, f.InstanceRef) || !slices.Contains(consumer.LocalActions, f.InstanceRef+"/"+f.Action) {
		return nil
	}
	svc, identity, e := s.authorizedBindingLocked(f.InstanceRef, bearer, true, false)
	if e != nil || svc.Access.CredentialEnv == "" || s.state.Published[f.InstanceRef].Revision != "" {
		return nil
	}
	if _, controller := s.cfg.ExecutionPolicies[f.InstanceRef]; controller {
		return nil
	}
	for _, p := range s.cfg.ExecutionPolicies {
		if p.InstanceRef == f.InstanceRef {
			return nil
		}
	}
	src := Source{Channel: c.channel, App: f.App}
	if !slices.Contains(s.sourceAppLocked(src).WorkerIDs, f.WorkerID) {
		return nil
	}
	for _, member := range svc.Actions {
		dst := member.Source
		if member.Name != f.Action || dst.Channel != c.channel || !s.localMemberLocked(f.InstanceRef, dst) || f.ExpectedSource != nil && *f.ExpectedSource != dst {
			continue
		}
		info, ok := s.readyActionLocked(dst)
		workers := s.sourceAppLocked(dst).WorkerIDs
		if !ok || info.Revision != "" || len(workers) == 0 {
			return nil
		}
		return &protocol.ExecutionRoute{Mode: "ordinary", Controller: src, ControllerWorkers: []string{f.WorkerID},
			DeviceWorkers: workers, Identity: identity, InstanceRef: f.InstanceRef, Local: true, Targets: map[string]Source{f.Action: dst},
			LeaseID: protocol.ID("lease_"), ExpiresAtMS: time.Now().Add(2 * time.Second).UnixMilli()}
	}
	return nil
}
