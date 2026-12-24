package ois

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"time"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-core/wire"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

const localSource = "ois.internal"

type EventSource struct {
	Channel string `json:"channel" yaml:"channel"`
	App     string `json:"app" yaml:"app"`
	Event   string `json:"event" yaml:"event"`
}
type BoundEvent struct {
	Name   string      `json:"name" yaml:"name"`
	Source EventSource `json:"source" yaml:"source"`
}
type ActionSubscription struct {
	Origin *appOrigin `json:"origin,omitempty" yaml:"-"`
	Source struct {
		InstanceRef string `json:"instance_ref" yaml:"instance_ref"`
		Event       string `json:"event" yaml:"event"`
	} `json:"source" yaml:"source"`
	Target struct {
		InstanceRef string `json:"instance_ref" yaml:"instance_ref"`
		Action      string `json:"action" yaml:"action"`
	} `json:"target" yaml:"target"`
	InputMapping  map[string]string `json:"input_mapping,omitempty" yaml:"input_mapping,omitempty"`
	CredentialEnv string            `json:"credential_env" yaml:"credential_env"`
}

func (sub ActionSubscription) valid() bool {
	if !validID(sub.Source.InstanceRef) || !validID(sub.Source.Event) || !validID(sub.Target.InstanceRef) || !validID(sub.Target.Action) || sub.CredentialEnv == "" {
		return false
	}
	for k, v := range sub.InputMapping {
		if k == "" || v == "" {
			return false
		}
	}
	return true
}

// Resolve the two independent grants under the consuming identity. Reading
// a source event alone never authorizes calling the target.
func (s *Server) bindEventLocked(sub ActionSubscription) (EventSource, Source, string, bool) {
	var source EventSource
	var target Source
	sourceToken := os.Getenv(sub.CredentialEnv)
	targetToken := sourceToken
	if sub.Origin != nil {
		scope, allowed := s.appScopeLocked(*sub.Origin, sub.Source.InstanceRef, sub.Target.InstanceRef)
		if !allowed || scope.credentialEnv(sub.Source.InstanceRef) != sub.CredentialEnv {
			return source, target, "", false
		}
		targetToken = scope.token(sub.Target.InstanceRef)
	}
	if sourceToken == "" || targetToken == "" {
		return source, target, "", false
	}
	from, _, err := s.authorizedBindingLocked(sub.Source.InstanceRef, sourceToken, true, false)
	if err != nil {
		return source, target, "", false
	}
	to, _, err := s.authorizedBindingLocked(sub.Target.InstanceRef, targetToken, true, false)
	if err != nil {
		return source, target, "", false
	}
	for _, m := range from.Events {
		if m.Name == sub.Source.Event {
			source = m.Source
		}
	}
	for _, m := range to.Actions {
		if m.Name == sub.Target.Action {
			target = m.Source
		}
	}
	return source, target, targetToken, source.Channel != "" && target.Channel != "" && target.App != "oic"
}

type localJob struct {
	Relay          *relayScope `json:"relay,omitempty"`
	EventID        string      `json:"event_id,omitempty"`
	Cursor         string      `json:"cursor,omitempty"`
	PreviousCursor string      `json:"previous_cursor,omitempty"`
	Request        execRequest `json:"request"`
	Subscription   string      `json:"subscription,omitempty"`
	Revision       string      `json:"revision"`
	Source         EventSource `json:"source,omitempty"`
	Missing        string      `json:"missing,omitempty"`
}

func (s *Server) queueLocal(ctx context.Context, tx *sql.Tx, job localJob, principal, id string) (string, error) {
	body, err := json.Marshal(job)
	if err != nil {
		return "", err
	}
	cfg := s.cfg.Core
	now := time.Now().UTC()
	deadline := now.Add(duration(s.cfg.Server.RequestTimeoutMS))
	channel := job.Request.ExpectedSource.Channel
	key := "channel:" + channel
	if s.sdkPeerLocked(channel) != "" {
		key = ""
	}
	e := wire.Envelope{V: 1, Realm: cfg.Realm, From: localSource, To: cfg.Endpoint, Kind: "command", Type: "oi.dispatch", SchemaVersion: 1, MessageID: protocol.ID("local_"), RequestID: id, CreatedAt: now, Deadline: &deadline, RoutingKey: key, Payload: body}
	return storage.RequestKey(e, principal), s.native.store.QueueLocal(ctx, tx, e, principal)
}

func (s *Server) subscriptionRevisionLocked(sub ActionSubscription, src EventSource, dst Source) string {
	data, _ := json.Marshal([]any{sub, src, dst, s.state.Bindings[sub.Source.InstanceRef].Access, s.state.Bindings[sub.Target.InstanceRef].Access, s.state.Channels[src.Channel].ExpectedHostID, s.state.Channels[dst.Channel].ExpectedHostID})
	return storage.Digest(string(data))
}

// Record a single immutable fact, plus a separate owned delivery for each
// matching subscription. A v1 target only receives its ordinary action input.
func (c *connection) publish(ctx context.Context, app protocol.AppInfo, f protocol.Frame) outcome {
	return c.s.publishEvent(ctx, c, c.channel, c.hostID, app, f, nil, nil)
}

func (s *Server) publishEvent(ctx context.Context, c *connection, channel, host string, app protocol.AppInfo, f protocol.Frame, envelope *wire.Envelope, raw []byte) outcome {
	fail := func(code, msg string) outcome { return outcome{err: protocol.Err(code, msg)} }
	if s.native == nil {
		return fail("UNAVAILABLE", "events require Core")
	}
	if f.EventID == "" || len(f.EventID) > 200 || !validID(f.Event) || !slices.ContainsFunc(app.Events, func(e protocol.EventInfo) bool { return e.Name == f.Event }) {
		return fail("INVALID_REQUEST", "unknown event or invalid event ID")
	}
	if f.Payload == nil {
		f.Payload = map[string]any{}
	}
	src := EventSource{channel, app.App, f.Event}
	s.mu.RLock()
	defer s.mu.RUnlock()
	allowed := false
	for _, binding := range s.state.Bindings {
		for _, event := range binding.Events {
			if event.Source == src {
				allowed = true
			}
		}
	}
	if !allowed || (c != nil && s.live[channel] != c) || (c == nil && s.sdkPeerLocked(channel) != host) {
		return fail("FORBIDDEN", "event source is not published")
	}
	id := storage.Digest(channel, host, app.App, f.Event, f.EventID)
	store := s.native.store
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		return fail("UNAVAILABLE", "cannot persist event")
	}
	defer tx.Rollback()
	if err = s.lockCatalog(ctx, tx, false); err != nil {
		return fail("UNAVAILABLE", "catalog changed; retry publication with the same event ID")
	}
	if c != nil {
		if err = store.CheckOwner(ctx, tx, c.ownership); err != nil {
			return fail("OWNERSHIP_CHANGED", "event owner changed")
		}
	} else if envelope != nil {
		if err = store.RememberMessage(ctx, tx, *envelope, raw); err != nil {
			if errors.Is(err, storage.ErrMessageChanged) {
				return fail("EVENT_CONFLICT", "message ID reused")
			}
			return fail("UNAVAILABLE", "cannot store message")
		}
	}
	body, _ := json.Marshal(f.Payload)
	fresh, err := store.RememberEvent(ctx, tx, "oi.publication", id, body)
	if errors.Is(err, storage.ErrMessageChanged) {
		return fail("EVENT_CONFLICT", "different content was already published for this event ID")
	}
	if err != nil {
		return fail("UNAVAILABLE", "event record unavailable")
	}
	if fresh {
		if _, err := tx.ExecContext(ctx, "INSERT INTO loom_ois_event_names(ns,original_id,event_ref) VALUES($1,$2,$3)", store.Namespace, f.EventID, id); err != nil {
			return fail("UNAVAILABLE", "cannot index event")
		}
		if err := s.stageEvent(ctx, tx, src, id, f.Payload, body); err != nil {
			return fail("UNAVAILABLE", "cannot stage subscriber delivery")
		}
		for slug, sub := range s.state.Subscriptions {
			source, target, credential, ok := s.bindEventLocked(sub)
			if !ok || src != source {
				if !ok && s.declaredSourceLocked(sub, src) {
					if err := s.stageDelivery(ctx, tx, id, slug, s.subscriptionRevisionLocked(sub, src, target), "", "FORBIDDEN"); err != nil {
						return fail("UNAVAILABLE", "cannot record revoked subscription")
					}
				}
				continue
			}
			rev := s.subscriptionRevisionLocked(sub, source, target)
			job := localJob{Subscription: slug, Revision: rev, Source: src}
			args := f.Payload
			if len(sub.InputMapping) > 0 {
				args = map[string]any{}
				for name, key := range sub.InputMapping {
					v, present := f.Payload[key]
					if !present {
						job.Missing = key
						break
					}
					args[name] = v
				}
			}
			decision := storage.Digest(id, slug, rev)
			job.Request = execRequest{InstanceRef: sub.Target.InstanceRef, Action: sub.Target.Action, ExpectedSource: &target, Arguments: args, IdempotencyKey: decision, ExpectedRevision: s.state.Published[sub.Target.InstanceRef].Revision}
			_, err = s.queueLocal(ctx, tx, job, secretDigest(credential), decision)
			if err == nil {
				err = s.stageDelivery(ctx, tx, id, slug, rev, decision, "")
			}
			if err != nil {
				return fail("UNAVAILABLE", "cannot stage event delivery")
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fail("UNAVAILABLE", "event acceptance is unconfirmed")
	}
	// Never expose target names, credentials or replies to the publisher.
	result, _ := json.Marshal(map[string]any{"event_id": f.EventID, "event_ref": id, "accepted": true, "duplicate": !fresh})
	return outcome{result: result}
}
func (s *Server) executeLocal(ctx context.Context, w storage.Work) (string, outcome) {
	reject := func(code, msg string) (string, outcome) { return "", outcome{err: protocol.Err(code, msg)} }
	var job localJob
	if w.Command.Type != "oi.dispatch" || decodeJSONNumbers(w.Command.Payload, &job) != nil || job.Request.ExpectedSource == nil {
		return reject("INVALID_REQUEST", "bad internal dispatch")
	}
	if !time.Now().Before(*w.Command.Deadline) {
		if w.Redelivery {
			return reject("CALL_RESULT_UNKNOWN", "event delivery was not confirmed before expiry")
		}
		return reject("DEADLINE_EXCEEDED", "delivery expired before dispatch")
	}
	if job.EventID != "" {
		return s.dispatchEvent(ctx, w, job)
	}
	if job.Relay != nil {
		return s.executeRelay(ctx, w, job)
	}
	s.mu.RLock()
	sub := s.state.Subscriptions[job.Subscription]
	src, dst, credential, ok := s.bindEventLocked(sub)
	authorized := ok && job.Source == src && *job.Request.ExpectedSource == dst && secretDigest(credential) == w.Principal && job.Revision == s.subscriptionRevisionLocked(sub, src, dst)
	s.mu.RUnlock()
	if !authorized {
		return reject("FORBIDDEN", "subscription or grant changed")
	}
	if job.Missing != "" {
		return reject("INVALID_ARGUMENT", "missing event field "+job.Missing)
	}
	ctx, cancel := context.WithTimeout(ctx, duration(s.cfg.Server.RequestTimeoutMS))
	defer cancel()
	ctx = context.WithValue(ctx, nativeCommandKey{}, w)
	req := job.Request
	return s.invoke(ctx, req.InstanceRef, req.Action, req.Arguments, credential, true, "", req.ExpectedSource, req.IdempotencyKey, req.ExpectedRevision)
}
