package ois

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Never serialize the persisted subscription directly. It contains the
// principal digest, and callers on a device need only its current validity.
func (s *Server) appSubscriptionViewLocked(id string, sub appSubscription, admin bool) map[string]any {
	_, principal, granted := s.subscriberLocked(sub)
	sourceMatches := false
	for _, event := range s.state.Bindings[sub.InstanceRef].Events {
		if event.Name == sub.Event && event.Source == sub.Source {
			sourceMatches = true
			break
		}
	}
	c := s.registeredLocked(sub.Channel)
	online := c != nil && c.registered
	worker := online && s.workerRegisteredLocked(sub.Channel, sub.App, sub.Worker)
	row := map[string]any{
		"id": id, "channel": sub.Channel, "app": sub.App, "worker": sub.Worker,
		"instance_ref": sub.InstanceRef, "event": sub.Event, "created_at": nil,
		"source_matches": sourceMatches, "principal_matches": principal != "" && principal == sub.Principal,
		"channel_online": online, "worker_registered": worker, "active": worker && granted && sourceMatches,
	}
	if !sub.CreatedAt.IsZero() {
		row["created_at"] = sub.CreatedAt
	}
	if admin {
		row["source"] = sub.Source
		row["last_delivery"] = nil
		if sub.Principal != "" {
			row["principal_fingerprint"] = hex.EncodeToString(s.catalogMAC("app-subscription", []byte(sub.Principal))[:6])
		}
	}
	return row
}

func (s *Server) adminAppSubscriptions(w http.ResponseWriter, r *http.Request, p []string) {
	missing := func() { writeError(w, 404, "", protocol.Err("NOT_FOUND", "App subscription not found")) }
	q := r.URL.Query()
	limit := 100
	if q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || n < 1 || n > 200 {
			writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "limit must be 1..200"))
			return
		}
		limit = n
	}
	if len(p) > 2 || (len(p) == 2 && !validID(p[1])) {
		missing()
		return
	}
	cursor := q.Get("cursor")
	if cursor != "" && !validID(cursor) {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "invalid cursor"))
		return
	}
	items := []map[string]any{}
	result := map[string]any{}
	s.mu.RLock()
	for _, id := range keys(s.state.AppSubscriptions) {
		sub := s.state.AppSubscriptions[id]
		if len(p) == 2 {
			if p[1] != id {
				continue
			}
		} else if id <= cursor || (q.Has("channel") && q.Get("channel") != sub.Channel) || (q.Has("app") && q.Get("app") != sub.App) {
			continue
		}
		if len(items) == limit {
			result["next_cursor"] = items[limit-1]["id"]
			break
		}
		items = append(items, s.appSubscriptionViewLocked(id, sub, true))
	}
	s.mu.RUnlock()

	if err := s.addLastAppDeliveries(r.Context(), items); err != nil {
		writeError(w, 503, "", protocol.Err("UNAVAILABLE", "delivery trace unavailable"))
		return
	}
	if len(p) == 2 {
		if len(items) == 0 {
			missing()
			return
		}
		writeJSON(w, 200, items[0])
		return
	}
	result["items"] = items
	writeJSON(w, 200, result)
}

// Select only the most recent publication for each runtime subscription on
// this page. Its revision is the target worker. Query Core after releasing
// the event rows so a single-connection store can instance both reads.
func (s *Server) addLastAppDeliveries(ctx context.Context, items []map[string]any) error {
	if s.native == nil || len(items) == 0 {
		return nil
	}
	store := s.native.store
	args := []any{store.Namespace}
	keys := make([]string, 0, len(items))
	byID := make(map[string]map[string]any, len(items))
	for _, item := range items {
		keys = append(keys, fmt.Sprintf("($%d,$%d)", len(args)+1, len(args)+2))
		args = append(args, item["id"], item["worker"])
		byID[item["id"].(string)] = item
	}
	rows, err := store.DB.QueryContext(ctx, `WITH page(id,worker) AS (VALUES `+strings.Join(keys, ",")+`),
        ranked AS (
            SELECT d.subscription,d.event_id,d.request_id,d.code,e.seq,
                ROW_NUMBER() OVER (PARTITION BY d.subscription ORDER BY e.seq DESC) AS n
            FROM page p JOIN loom_ois_deliveries d ON d.ns=$1 AND d.subscription=p.id AND d.revision=p.worker
            JOIN loom_ois_events e ON e.ns=d.ns AND e.event_id=d.event_id
        ) SELECT subscription,event_id,request_id,code,seq FROM ranked WHERE n=1`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, event, req, code string
		var seq int64
		if err := rows.Scan(&id, &event, &req, &code, &seq); err != nil {
			return err
		}
		last := map[string]any{"event_ref": event, "position": seq, "status": "accepted"}
		if code != "" {
			last["status"], last["code"] = "rejected", code
		}
		if req != "" {
			last["request_id"] = req
		}
		byID[id]["last_delivery"] = last
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range items {
		last, _ := item["last_delivery"].(map[string]any)
		req, _ := last["request_id"].(string)
		if req == "" {
			continue
		}
		records, err := store.Requests(ctx, req, 10)
		if err != nil {
			return err
		}
		for _, rec := range records {
			if rec.Command.From == localSource && rec.Command.Type == "oi.dispatch" {
				trace := traceRecord(rec)
				last["status"] = trace["status"]
				if code, ok := trace["code"]; ok {
					last["code"] = code
				}
				break
			}
		}
	}
	return nil
}
