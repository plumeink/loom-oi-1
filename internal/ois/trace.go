package ois

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func (s *Server) declaredSourceLocked(sub ActionSubscription, src EventSource) bool {
	for _, e := range s.state.Bindings[sub.Source.InstanceRef].Events {
		if e.Name == sub.Source.Event && e.Source == src {
			return true
		}
	}
	return false
}
func (s *Server) stageDelivery(ctx context.Context, tx *sql.Tx, event, subscription, revision, request, code string) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO loom_ois_deliveries(ns,event_id,subscription,revision,request_id,code) VALUES($1,$2,$3,$4,$5,$6)", s.native.store.Namespace, event, subscription, revision, request, code)
	return err
}

// Never include the original arguments, receipt result, principal digest,
// instance credentials, or a worker-supplied error message in diagnostics.
func traceRecord(r storage.RequestRecord) map[string]any {
	e := r.Command
	row := map[string]any{"request_id": e.RequestID, "message_id": e.MessageID, "direction": r.Direction, "status": r.Stage, "created_at": e.CreatedAt, "source": e.From, "target": e.To, "type": e.Type}
	if e.RoutingKey != "" {
		row["routing_key"] = e.RoutingKey
	}
	if r.Receipt != nil {
		var receipt struct {
			Call     string          `json:"call_id"`
			Error    *protocol.Error `json:"error"`
			Children []localReceipt  `json:"local_calls"`
		}
		row["status"] = r.Receipt.Status
		if workerDelivery(e) {
			switch r.Receipt.Status {
			case "unknown":
				row["status"] = "delivered_unconfirmed"
			case "failed":
				row["status"] = "rejected"
			}
		}
		row["receipt_id"] = r.Receipt.MessageID
		if json.Unmarshal(r.Receipt.Payload, &receipt) == nil {
			if receipt.Call != "" {
				row["call_id"] = receipt.Call
			}
			if receipt.Error != nil {
				row["code"] = receipt.Error.Code
			}
			if len(receipt.Children) > 0 {
				children := []any{}
				for _, child := range receipt.Children {
					children = append(children, map[string]any{"child_id": child.Child, "status": child.Status, "call_id": child.Call})
				}
				row["children"] = children
			}
		}
	}
	return row
}
func (s *Server) trace(w http.ResponseWriter, r *http.Request, p []string) {
	missing := func() { writeError(w, 404, "", protocol.Err("NOT_FOUND", "trace unavailable")) }
	unavailable := func() { writeError(w, 503, "", protocol.Err("UNAVAILABLE", "trace storage unavailable")) }
	if s.native == nil || len(p) > 2 {
		missing()
		return
	}
	id := ""
	if len(p) == 2 {
		id = p[1]
	}
	limit := 50
	if r.URL.Query().Has("limit") {
		n, err := strconv.Atoi(r.URL.Query().Get("limit"))
		if err != nil || n < 1 || n > 200 {
			writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "limit must be 1..200"))
			return
		}
		limit = n
	}
	ctx := r.Context()
	store := s.native.store
	items := []map[string]any{}
	if p[0] == "requests" {
		records, err := store.Requests(ctx, id, limit)
		if err != nil {
			unavailable()
			return
		}
		for _, rec := range records {
			items = append(items, traceRecord(rec))
		}
	} else {
		rows, err := store.DB.QueryContext(ctx, `SELECT e.seq,e.event_id,d.subscription,d.revision,d.request_id,d.code
         FROM loom_ois_events e LEFT JOIN loom_ois_deliveries d ON e.ns=d.ns AND e.event_id=d.event_id
         WHERE e.ns=$1 AND ($2='' OR e.event_id=$2 OR EXISTS(SELECT 1 FROM loom_ois_event_names n WHERE n.ns=e.ns AND n.original_id=$2 AND n.event_ref=e.event_id))
         ORDER BY e.seq DESC,d.subscription LIMIT $3`, store.Namespace, id, limit)
		if err != nil {
			unavailable()
			return
		}
		for rows.Next() {
			var seq int64
			var ref string
			var sub, rev, req, code sql.NullString
			if err := rows.Scan(&seq, &ref, &sub, &rev, &req, &code); err != nil {
				rows.Close()
				unavailable()
				return
			}
			row := map[string]any{"event_ref": ref, "position": seq, "status": "accepted"}
			if sub.Valid {
				row["subscription"], row["revision"] = sub.String, rev.String
			}
			if code.String != "" {
				row["status"], row["code"] = "rejected", code.String
			}
			if req.String != "" {
				row["request_id"] = req.String
			}
			items = append(items, row)
		}
		rows.Close()
		if rows.Err() != nil {
			unavailable()
			return
		}
		for _, row := range items {
			if key, _ := row["request_id"].(string); key != "" {
				records, err := store.Requests(ctx, key, 10)
				if err != nil {
					unavailable()
					return
				}
				for _, rec := range records {
					if rec.Command.From == localSource {
						for k, v := range traceRecord(rec) {
							row[k] = v
						}
						break
					}
				}
			}
		}
	}
	if id != "" && len(items) == 0 {
		missing()
		return
	}
	if id != "" && len(items) == 1 {
		writeJSON(w, 200, items[0])
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}
