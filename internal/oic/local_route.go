package oic

import (
	"context"
	"slices"
	"sync/atomic"
	"time"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type localRouteKey struct{ worker, service, action string }
type localRoute struct {
	route    *protocol.ExecutionRoute
	deadline time.Time
	count    atomic.Int64
}

func (p *connection) cacheRoute(w *worker, f protocol.Frame, r *protocol.ExecutionRoute) {
	ttl := time.Until(time.UnixMilli(r.ExpiresAtMS))
	if !r.Local || r.Mode != "ordinary" || r.LeaseID == "" || ttl <= 0 || ttl > 2*time.Second || r.InstanceRef != f.InstanceRef ||
		!slices.Contains(r.ControllerWorkers, w.identity) || r.Controller.App != f.App || r.Targets[f.Action].Channel != r.Controller.Channel {
		return
	}
	k := localRouteKey{w.identity, f.InstanceRef, f.Action}
	lease := &localRoute{route: r, deadline: time.Now().Add(ttl)}
	p.localRoutes.Store(k, lease)
	time.AfterFunc(ttl, func() { p.localRoutes.CompareAndDelete(k, lease) })
}

func (h *Host) tryLocal(ctx context.Context, p *connection, w *worker, f protocol.Frame, sent func()) (protocol.Frame, bool) {
	if f.Type != "request" || f.Target != "instance" || f.ParentCallID != "" || f.ExpectedRevision != "" || f.OperationID != "" {
		return protocol.Frame{}, false
	}
	key := localRouteKey{w.identity, f.InstanceRef, f.Action}
	raw, ok := p.localRoutes.Load(key)
	if !ok {
		return protocol.Frame{}, false
	}
	lease := raw.(*localRoute)
	r := lease.route
	source := r.Targets[f.Action]
	target := h.pinnedWorker(p, source.App, source.Action, r.DeviceWorkers)
	if target == nil || f.ExpectedSource != nil && *f.ExpectedSource != source || time.Now().After(lease.deadline) || lease.count.Add(1) > 128 {
		p.localRoutes.CompareAndDelete(key, lease)
		return protocol.Frame{}, false
	}
	select {
	case <-p.Done():
		return workerError(f.CallID, "CHANNEL_UNAVAILABLE", "inactive connection"), true
	default:
	}
	if sent != nil {
		sent()
	}
	// Preserve the target's idempotency scope from both layers of OIS dispatch.
	childID := storage.Digest(source.Channel, f.App, "", f.ChildID)
	idem := storage.Digest("oi.app.idempotency.v1", r.Identity, f.InstanceRef, childID)
	request := protocol.Frame{Type: "invoke", App: source.App, Action: source.Action, CallID: protocol.ID("local_"), Input: f.Input,
		Context: protocol.Context{AccessIdentity: r.Identity, InstanceRef: f.InstanceRef, IdempotencyKey: idem}}
	if request.Input == nil {
		request.Input = map[string]any{}
	}
	reply := h.receiveInvoke(context.WithValue(ctx, workerPin{}, target), p, request)
	reply.CallID = f.CallID
	return reply, true
}
