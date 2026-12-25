package ois

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"slices"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-core/wire"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// The device credential authenticates the channel. Its application must
// still have an explicit consumption scope and a separate instance grant.
type appOrigin struct {
	Channel string `json:"channel"`
	Host    string `json:"host"`
	App     string `json:"app"`
}

func (c *connection) origin(f protocol.Frame) appOrigin { return appOrigin{c.channel, c.hostID, f.App} }
func (o appOrigin) principal(token string) string {
	return storage.Digest("app", o.Channel, o.Host, o.App, token)
}

// The allowlist controls membership. An explicit override with a missing
// token never widens access by falling back to the default credential.
func (a AppConsumer) credentialEnv(instance string) string {
	if env, ok := a.Credentials[instance]; ok {
		return env
	}
	return a.CredentialEnv
}

func (a AppConsumer) token(instance string) string {
	return os.Getenv(a.credentialEnv(instance))
}

func (s *Server) appScopeLocked(o appOrigin, instances ...string) (AppConsumer, bool) {
	ch := s.state.Channels[o.Channel]
	scope, ok := ch.AppConsumers[o.App]
	if !ok || ch.ExpectedHostID != o.Host {
		return AppConsumer{}, false
	}
	if len(instances) == 0 && !slices.ContainsFunc(scope.Instances, func(id string) bool { return scope.token(id) != "" }) {
		return AppConsumer{}, false
	}
	for _, id := range instances {
		if !slices.Contains(scope.Instances, id) || scope.token(id) == "" {
			return AppConsumer{}, false
		}
	}
	return scope, true
}
func appReply(value any) outcome {
	data, err := json.Marshal(value)
	if err != nil || len(data) > protocol.MaxFrameBytes-1024 {
		return outcome{err: protocol.Err("RESULT_TOO_LARGE", "request response exceeds channel limit")}
	}
	return outcome{result: data}
}
func appDenied() outcome {
	return outcome{err: protocol.Err("FORBIDDEN", "App consumer authorization required")}
}

func (c *connection) appCatalog(f protocol.Frame) outcome {
	s := c.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	scope, ok := s.appScopeLocked(c.origin(f))
	if !ok {
		return appDenied()
	}
	rows := []any{}
	for _, id := range scope.Instances {
		token := scope.token(id)
		if token == "" {
			continue
		}
		svc, _, err := s.authorizedBindingLocked(id, token, true, false)
		if err != nil {
			continue
		}
		row := map[string]any{"id": id, "events": svc.Events}
		actions := []any{}
		ready := true
		for _, m := range svc.Actions {
			a := s.resolveMemberLocked(m)
			if !s.availableLocked(a.Source) {
				ready = false
			}
			info := map[string]any{"name": a.Name, "description": a.Description, "source": a.Source, "inputSchema": a.InputSchema}
			if descriptor, _ := s.catalogActionLocked(a.Source); descriptor.Revision != "" {
				info["action_revision"] = descriptor.Revision
			}
			actions = append(actions, info)
		}
		if published, ok := s.state.Published[id]; ok {
			published.describe(row)
		}
		row["ready"], row["actions"] = ready, actions
		rows = append(rows, row)
	}
	return appReply(map[string]any{"instance_id": s.state.InstanceID, "instances": rows})
}
func (c *connection) requestKey(f protocol.Frame, token string) string {
	return storage.RequestKey(wire.Envelope{Realm: c.s.cfg.Core.Realm, From: localSource, To: c.s.cfg.Core.Endpoint, RequestID: f.ChildID}, c.origin(f).principal(token))
}
func (c *connection) activeStatus(ctx context.Context, f protocol.Frame) outcome {
	s := c.s
	if s.native == nil || f.ChildID == "" {
		return appDenied()
	}
	s.mu.RLock()
	scope, ok := s.appScopeLocked(c.origin(f))
	s.mu.RUnlock()
	if !ok {
		return appDenied()
	}
	// The CLI normally supplies only a request ID. Resolve that ID under
	// the current principals before cancelling anything. Different tokens
	// may legitimately have used the same ID.
	keys := map[string]bool{}
	for _, instance := range scope.Instances {
		if token := scope.token(instance); token != "" && (f.InstanceRef == "" || instance == f.InstanceRef) {
			keys[c.requestKey(f, token)] = true
		}
	}
	key := ""
	for candidate := range keys {
		if len(keys) > 1 {
			_, _, err := s.native.store.CheckRequest(ctx, candidate, false)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return outcome{err: protocol.Err("UNAVAILABLE", "cannot access request")}
			}
			if key != "" {
				return outcome{err: protocol.Err("REQUEST_CONFLICT", "request ID matches multiple instance credentials")}
			}
		}
		key = candidate
	}
	if key == "" {
		return outcome{err: protocol.Err("NOT_FOUND", "no matching request")}
	}
	return s.requestState(ctx, key, f.ChildID, f.Type == "request_cancel")
}
func (c *connection) activeCall(ctx context.Context, f protocol.Frame, scope AppConsumer, bearer string) outcome {
	s := c.s
	origin := c.origin(f)
	s.mu.RLock()
	locked := true
	defer func() {
		if locked {
			s.mu.RUnlock()
		}
	}()
	instance, _, problem := s.authorizedBindingLocked(f.InstanceRef, bearer, true, false)
	if problem != nil {
		return outcome{err: problem}
	}
	var src Source
	for _, member := range instance.Actions {
		if member.Name == f.Action {
			src = member.Source
			break
		}
	}
	if src.Channel == "" || f.ExpectedSource != nil && src != *f.ExpectedSource {
		return outcome{err: protocol.Err("BINDING_CHANGED", "request source no longer available")}
	}
	principal := origin.principal(bearer)
	key := c.requestKey(f, bearer)
	req := execRequest{InstanceRef: f.InstanceRef, Action: f.Action, ExpectedSource: &src, ExpectedRevision: f.ExpectedRevision, Arguments: f.Input, IdempotencyKey: key}
	relay := relayScope{Origin: &origin, Host: s.state.Channels[src.Channel].ExpectedHostID, Environment: scope.credentialEnv(f.InstanceRef), Access: s.state.Bindings[f.InstanceRef].Access, Secure: true}
	relay.DeviceRegistry = f.Target == "registry"
	job := localJob{Request: req, Relay: &relay}
	fail := func() outcome { return outcome{err: protocol.Err("UNAVAILABLE", "cannot persist active request")} }
	store := s.native.store
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		return fail()
	}
	defer tx.Rollback()
	if store.CheckOwner(ctx, tx, c.ownership) != nil {
		return appDenied()
	}
	data, err := json.Marshal(job)
	if err != nil {
		return fail()
	}
	digest := storage.Digest(string(data))
	created, err := tx.ExecContext(ctx, "INSERT INTO loom_ois_app_calls(ns,slot,digest) VALUES($1,$2,$3) ON CONFLICT DO NOTHING", store.Namespace, key, digest)
	if err != nil {
		return fail()
	}
	n, err := created.RowsAffected()
	if err != nil {
		return fail()
	}
	if n == 0 {
		var old string
		if err = tx.QueryRowContext(ctx, "SELECT digest FROM loom_ois_app_calls WHERE ns=$1 AND slot=$2", store.Namespace, key).Scan(&old); err != nil {
			return fail()
		}
		if old != digest {
			return outcome{err: protocol.Err("REQUEST_CONFLICT", "active request identity reused")}
		}
	} else if _, err = s.queueLocal(ctx, tx, job, principal, f.ChildID); err != nil {
		return fail()
	}
	if err = tx.Commit(); err != nil {
		return outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "active request acceptance unknown")}
	}
	s.mu.RUnlock()
	locked = false
	_, result := s.awaitRelay(ctx, key, f.ChildID)
	return result
}

func (c *connection) actionSubscription(f protocol.Frame) outcome {
	s := c.s
	if s.native == nil {
		return appDenied()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	origin := c.origin(f)
	scope, ok := s.appScopeLocked(origin)
	if !ok {
		return appDenied()
	}
	mine := func(sub ActionSubscription) bool { return sub.Origin != nil && *sub.Origin == origin }
	if f.Type == "subscriptions" {
		rows := []any{}
		for _, id := range keys(s.state.Subscriptions) {
			sub := s.state.Subscriptions[id]
			if !mine(sub) {
				continue
			}
			src, dst, _, active := s.bindEventLocked(sub)
			rows = append(rows, map[string]any{"id": id, "source": sub.Source, "target": sub.Target, "input_mapping": sub.InputMapping, "active": active, "revision": s.subscriptionRevisionLocked(sub, src, dst)})
		}
		// Workers can inspect only their own subscriptions. The local OIC
		// command can also see its channel's Apps within its instance grant.
		runtime := []any{}
		for _, id := range keys(s.state.AppSubscriptions) {
			sub := s.state.AppSubscriptions[id]
			if sub.Channel != origin.Channel || !slices.Contains(scope.Instances, sub.InstanceRef) {
				continue
			}
			if origin.App != "oic" && (origin.App != sub.App || f.WorkerID != sub.Worker) {
				continue
			}
			token := scope.token(sub.InstanceRef)
			if token == "" {
				continue
			}
			if source, ok := s.eventSourceLocked(sub.InstanceRef, sub.Event, token, true); !ok || source != sub.Source {
				continue
			}
			runtime = append(runtime, s.appSubscriptionViewLocked(id, sub, false))
		}
		return appReply(map[string]any{"items": rows, "app_subscriptions": runtime})
	}
	next := cloneState(s.state)
	id := f.SubscriptionID
	if f.Type == "unsubscribe_action" {
		if !mine(next.Subscriptions[id]) {
			return appDenied()
		}
		delete(next.Subscriptions, id)
	} else {
		var sub ActionSubscription
		bytes, err := json.Marshal(f.Input)
		if err != nil || json.Unmarshal(bytes, &sub) != nil || sub.CredentialEnv != "" || sub.Origin != nil {
			return appDenied()
		}
		id, _ = f.Input["id"].(string)
		if !validID(id) {
			return outcome{err: protocol.Err("INVALID_REQUEST", "invalid subscription ID")}
		}
		if prior, exists := next.Subscriptions[id]; exists && !mine(prior) {
			return appDenied()
		}
		scope, ok := s.appScopeLocked(origin, sub.Source.InstanceRef, sub.Target.InstanceRef)
		if !ok {
			return appDenied()
		}
		sub.CredentialEnv, sub.Origin = scope.credentialEnv(sub.Source.InstanceRef), &origin
		if _, _, _, ok := s.bindEventLocked(sub); !sub.valid() || !ok {
			return appDenied()
		}
		next.Subscriptions[id] = sub
	}
	if err := s.saveLocked(next); err != nil {
		return outcome{err: protocol.Err("UNAVAILABLE", "cannot save subscription")}
	}
	s.state = next
	return appReply(map[string]any{"subscription_id": id, "active": f.Type == "subscribe_action"})
}
