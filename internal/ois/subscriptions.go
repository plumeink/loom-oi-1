package ois

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type appSubscription struct {
	CreatedAt    time.Time   `json:"created_at"`
	Start        string      `json:"start"`
	Registration string      `json:"registration"`
	Channel      string      `json:"channel"`
	App          string      `json:"app"`
	Worker       string      `json:"worker"`
	InstanceRef  string      `json:"instance_ref"`
	Event        string      `json:"event"`
	Source       EventSource `json:"source"`
	Principal    string      `json:"principal"`
}

func (s *Server) eventSourceLocked(instance, event, bearer string, secure bool) (EventSource, bool) {
	svc, _, err := s.authorizedBindingLocked(instance, bearer, secure, false)
	if err == nil {
		for _, e := range svc.Events {
			if e.Name == event {
				return e.Source, true
			}
		}
	}
	return EventSource{}, false
}
func (s *Server) subscriberLocked(sub appSubscription) (EventSource, string, bool) {
	consumer := s.state.Channels[sub.Channel].AppConsumers[sub.App]
	token := consumer.token(sub.InstanceRef)
	if !slices.Contains(consumer.Instances, sub.InstanceRef) || token == "" {
		return EventSource{}, "", false
	}
	src, ok := s.eventSourceLocked(sub.InstanceRef, sub.Event, token, true)
	principal := secretDigest(token)
	// Principal records who registered the subscription. Authority comes
	// from the current consumer grant, even after a successful key rotation.
	return src, principal, ok && (sub.Source == (EventSource{}) || src == sub.Source)
}

func (c *connection) changeSubscription(f protocol.Frame) outcome {
	s := c.s
	if s.native == nil || !validID(f.WorkerID) {
		return outcome{err: protocol.Err("UNAVAILABLE", "subscriptions require Core and a registered worker")}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live[c.channel] != c {
		return outcome{err: protocol.Err("CHANNEL_UNAVAILABLE", "connection closed")}
	}
	next := cloneState(s.state)
	id := f.SubscriptionID
	var prepare func(context.Context, *sql.Tx) error
	var start string
	if f.Type == "subscribe" {
		if !s.workerRegisteredLocked(c.channel, f.App, f.WorkerID) {
			return outcome{err: protocol.Err("FORBIDDEN", "inactive subscription worker")}
		}
		sub := appSubscription{Channel: c.channel, App: f.App, Worker: f.WorkerID, InstanceRef: f.InstanceRef, Event: f.Event}
		source, principal, ok := s.subscriberLocked(sub)
		if !ok {
			return outcome{err: protocol.Err("FORBIDDEN", "event source not granted")}
		}
		sub.Source, sub.Principal = source, principal
		sub.Registration = storage.Digest(c.channel, f.App, f.WorkerID, f.InstanceRef, f.Event, f.ChildID)
		binding := s.workerCursorBinding(sub)
		var from int64
		if f.Cursor != "" {
			if from, ok = s.readEventCursor(binding, f.Cursor); !ok {
				return outcome{err: protocol.Err("INVALID_CURSOR", "cursor does not belong to this consumer and event")}
			}
		}
		count := 0
		for slug, existing := range next.AppSubscriptions {
			if existing.Channel != c.channel {
				continue
			}
			count++
			if existing.Registration == sub.Registration {
				if existing.Source != source || (f.Cursor != "" && existing.Start != f.Cursor) {
					return outcome{err: protocol.Err("CONFLICT", "use a fresh request ID to change the subscription")}
				}
				return subscriptionResult(slug, existing.Start)
			}
		}
		if count >= 1024 {
			return outcome{err: protocol.Err("CAPACITY_EXCEEDED", "channel subscription limit reached")}
		}
		// A new lifetime needs a new delivery identity even if a worker
		// reuses its original call ID after an explicit unsubscribe.
		id = protocol.ID("sub_")
		sub.CreatedAt = time.Now().UTC()
		prepare = func(ctx context.Context, tx *sql.Tx) error {
			head, err := s.sourceHead(ctx, tx, source)
			if err != nil {
				return err
			}
			if f.Cursor == "" {
				from = head
			} else {
				// The same catalog lock protects both this check and the
				// reservation of the complete replay range from retention.
				if err := s.checkEventFloor(ctx, tx, s.originLocked(source), from); err != nil {
					return err
				}
			}
			if from < head {
				_, err = tx.ExecContext(ctx, "INSERT INTO loom_ois_replay(ns,subscription,after_seq,through_seq) VALUES($1,$2,$3,$4)", s.native.store.Namespace, id, from, head)
				if err != nil {
					return err
				}
			}
			start = s.eventCursor(binding, from)
			sub.Start = start
			next.AppSubscriptions[id] = sub
			return nil
		}
	} else {
		sub, ok := next.AppSubscriptions[id]
		if !ok || sub.Channel != c.channel || sub.App != f.App || sub.Worker != f.WorkerID {
			return outcome{err: protocol.Err("FORBIDDEN", "subscription owner mismatch")}
		}
		delete(next.AppSubscriptions, id)
	}
	if err := s.saveCatalogLocked(next, prepare); err != nil {
		if errors.Is(err, errCursorExpired) {
			return outcome{err: protocol.Err("CURSOR_EXPIRED", "checkpoint predates retained events; resync before subscribing")}
		}
		return outcome{err: protocol.Err("UNAVAILABLE", "retry subscription update")}
	}
	s.state = next
	return subscriptionResult(id, start)
}

func subscriptionResult(id, start string) outcome {
	reply := map[string]any{"subscription_id": id, "active": start != ""}
	if start != "" {
		reply["cursor"] = start
	}
	result, _ := json.Marshal(reply)
	return outcome{result: result}
}

// Worker IDs and bearer secrets are short-lived. Bind checkpoints to the
// consuming installation and exact published origin; grants are checked anew.
func (s *Server) workerCursorBinding(sub appSubscription) string {
	return storage.Digest("worker", sub.Channel, s.state.Channels[sub.Channel].ExpectedHostID, sub.App, sub.InstanceRef, sub.Event, s.originLocked(sub.Source))
}

func (s *Server) sourceHead(ctx context.Context, tx *sql.Tx, src EventSource) (int64, error) {
	var head int64
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(
        (SELECT MAX(seq) FROM loom_ois_events WHERE ns=$1 AND source=$2),
        (SELECT through_seq FROM loom_ois_event_floor WHERE ns=$1 AND source=$2),0)`,
		s.native.store.Namespace, s.originLocked(src)).Scan(&head)
	return head, err
}

func (s *Server) stageEvent(ctx context.Context, tx *sql.Tx, src EventSource, id string, payload map[string]any, body []byte) error {
	ns := s.native.store.Namespace
	// The head update serializes publishers, including different replicas.
	var seq int64
	err := tx.QueryRowContext(ctx, "INSERT INTO loom_ois_event_head(ns,seq) VALUES($1,1) ON CONFLICT(ns) DO UPDATE SET seq=loom_ois_event_head.seq+1 RETURNING seq", ns).Scan(&seq)
	if err != nil {
		return err
	}
	previous, err := s.sourceHead(ctx, tx, src)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO loom_ois_events(ns,seq,source,event_id,payload) VALUES($1,$2,$3,$4,$5)", ns, seq, s.originLocked(src), id, string(body))
	if err != nil {
		return err
	}
	for slug, sub := range s.state.AppSubscriptions {
		if sub.Source != src {
			continue
		}
		if err := s.stageWorkerEvent(ctx, tx, slug, sub, id, payload, previous, seq); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) stageWorkerEvent(ctx context.Context, tx *sql.Tx, slug string, sub appSubscription, id string, payload map[string]any, previous, seq int64) error {
	_, principal, ok := s.subscriberLocked(sub)
	if !ok {
		return s.stageDelivery(ctx, tx, id, slug, sub.Worker, "", "FORBIDDEN")
	}
	dst := Source{Channel: sub.Channel, App: sub.App}
	binding := s.workerCursorBinding(sub)
	job := localJob{EventID: id, Subscription: slug, Source: sub.Source, Revision: sub.Worker,
		PreviousCursor: s.eventCursor(binding, previous), Cursor: s.eventCursor(binding, seq),
		Request: execRequest{ExpectedSource: &dst, Arguments: payload}}
	request := storage.Digest("app", id, slug)
	if _, err := s.queueLocal(ctx, tx, job, principal, request); err != nil {
		return err
	}
	return s.stageDelivery(ctx, tx, id, slug, sub.Worker, request, "")
}

func (s *Server) dispatchEvent(ctx context.Context, w storage.Work, job localJob) (string, outcome) {
	ctx, cancel := context.WithDeadline(ctx, *w.Command.Deadline)
	defer cancel()
	attempt := max(10*time.Millisecond, duration(s.cfg.Server.RequestTimeoutMS)/4)
	// Each attempt gets a fresh call ID. A slow ACK for any attempt on
	// this connection completes the same logical delivery until expiry.
	p := &pendingCall{done: make(chan outcome, 1)}
	var attempts []string
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, id := range attempts {
			delete(s.pending, id)
		}
	}()
	reject := func(code, msg string) (string, outcome) { return "", outcome{err: protocol.Err(code, msg)} }
	for {
		s.mu.Lock()
		if len(attempts) > 0 {
			if err := s.refreshSharedLocked(ctx); err != nil {
				s.mu.Unlock()
				return attempts[0], outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "cannot revalidate delivery")}
			}
		}
		sub := s.state.AppSubscriptions[job.Subscription]
		src, _, ok := s.subscriberLocked(sub)
		if !ok || job.Revision != sub.Worker || src != job.Source {
			s.mu.Unlock()
			return reject("FORBIDDEN", "subscription changed or revoked")
		}
		conn := s.live[sub.Channel]
		if conn == nil || !conn.registered || (p.conn != nil && p.conn != conn) {
			s.mu.Unlock()
			if len(attempts) > 0 {
				return attempts[0], outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "subscriber disconnected")}
			}
			return reject("OWNERSHIP_CHANGED", "subscriber offline")
		}
		owner := conn.ownership
		id := protocol.ID("evt_")
		if p.conn == nil {
			p.conn = conn
		}
		s.pending[id] = p
		attempts = append(attempts, id)
		s.mu.Unlock()
		frame := protocol.Frame{Type: "event", CallID: id, EventID: job.EventID, SubscriptionID: job.Subscription,
			Cursor: job.Cursor, PreviousCursor: job.PreviousCursor,
			InstanceRef: sub.InstanceRef, Event: sub.Event, App: sub.App, WorkerID: sub.Worker, Payload: job.Request.Arguments}
		data, err := protocol.MarshalFrame(frame, false)
		if err != nil {
			return reject("RESULT_TOO_LARGE", "event exceeds transport limit")
		}
		// Renew a short lease before each send. A different owner can take
		// over after a crash, without reopening the fence on ordinary Actions.
		if err := s.native.store.BeforeDelivery(ctx, w, owner, attempt+attempt/4); err != nil {
			if len(attempts) > 1 {
				return attempts[0], outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "delivery lease lost")}
			}
			return reject("OWNERSHIP_CHANGED", "channel ownership or deadline changed")
		}
		w.Redelivery = true
		select {
		case result := <-p.done:
			return attempts[0], result
		default:
		}
		if err := conn.sendMessage(data); err != nil {
			conn.close()
			return id, outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "event delivery unconfirmed")}
		}
		select {
		case result := <-p.done:
			return id, result
		case <-ctx.Done():
			return id, outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "subscriber did not confirm")}
		case <-time.After(attempt):
		}
	}
}
