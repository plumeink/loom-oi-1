package ois

import (
	"crypto/hmac"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func (s *Server) originLocked(src EventSource) string {
	return storage.Digest(src.Channel, s.state.Channels[src.Channel].ExpectedHostID, src.App, src.Event)
}

func (s *Server) eventCursor(binding string, seq int64) string {
	pos := binary.BigEndian.AppendUint64(nil, uint64(seq))
	return base64.RawURLEncoding.EncodeToString(append(pos, s.catalogMAC(binding, pos)...))
}

func (s *Server) readEventCursor(binding, cursor string) (int64, bool) {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil || len(raw) != 40 || !hmac.Equal(s.catalogMAC(binding, raw[:8]), raw[8:]) {
		return 0, false
	}
	return int64(binary.BigEndian.Uint64(raw[:8])), true
}

// Cursors are scoped to this deployment, credential, publication and source.
// A fresh subscription starts at the current head instead of exposing history.
func (s *Server) eventStream(w http.ResponseWriter, r *http.Request) {
	fail := func(status int, code, msg string) { writeError(w, status, "", protocol.Err(code, msg)) }
	if s.native == nil {
		fail(503, "UNAVAILABLE", "events require Core")
		return
	}
	instance, event := r.URL.Query().Get("instance_ref"), r.URL.Query().Get("event")
	if !validID(instance) || !validID(event) {
		fail(400, "INVALID_REQUEST", "instance_ref and event are required")
		return
	}
	bearer := token(r)
	s.mu.RLock()
	src, ok := s.eventSourceLocked(instance, event, bearer, r.TLS != nil)
	origin := s.originLocked(src)
	s.mu.RUnlock()
	if !ok {
		fail(403, "FORBIDDEN", "event is not available")
		return
	}
	binding := storage.Digest("events", origin, instance, event, bearer)
	store := s.native.store
	ctx := r.Context()
	var seq int64
	if last := r.Header.Get("Last-Event-ID"); last != "" {
		var valid bool
		seq, valid = s.readEventCursor(binding, last)
		if !valid {
			fail(400, "INVALID_CURSOR", "invalid event cursor")
			return
		}
		if err := s.checkEventFloor(ctx, store.DB, origin, seq); err != nil {
			if errors.Is(err, errCursorExpired) {
				fail(http.StatusGone, "CURSOR_EXPIRED", "resync before subscribing")
			} else {
				fail(503, "UNAVAILABLE", "event position unavailable")
			}
			return
		}
	} else if err := store.DB.QueryRowContext(ctx, "SELECT seq FROM loom_ois_event_head WHERE ns=$1", store.Namespace).Scan(&seq); err != nil && !errors.Is(err, sql.ErrNoRows) {
		fail(503, "UNAVAILABLE", "event position unavailable")
		return
	}
	controller := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	if _, err := fmt.Fprint(w, ": subscribed\n\n"); err != nil || controller.Flush() != nil {
		return
	}
	ping := time.Now()
	for ctx.Err() == nil {
		s.mu.Lock()
		err := s.refreshSharedLocked(ctx)
		current, authorized := s.eventSourceLocked(instance, event, bearer, r.TLS != nil)
		valid := err == nil && authorized && s.originLocked(current) == origin && !s.closed
		s.mu.Unlock()
		if !valid {
			return
		}
		var next int64
		var id, data string
		// One snapshot prevents a slow client silently skipping a page
		// removed between the expiry check and the next read.
		var floor int64
		err = store.DB.QueryRowContext(ctx, `SELECT f.low,COALESCE(e.seq,0),COALESCE(e.event_id,''),COALESCE(e.payload,'')
            FROM (SELECT COALESCE((SELECT through_seq FROM loom_ois_event_floor WHERE ns=$1 AND source=$2),0) AS low) f
            LEFT JOIN (SELECT seq,event_id,payload FROM loom_ois_events WHERE ns=$1 AND source=$2 AND seq>$3 ORDER BY seq LIMIT 1) e ON true`,
			store.Namespace, origin, seq).Scan(&floor, &next, &id, &data)
		if err != nil {
			return
		}
		if seq < floor {
			_ = controller.SetWriteDeadline(time.Now().Add(30 * time.Second))
			_, _ = fmt.Fprint(w, "event: error\ndata: {\"code\":\"CURSOR_EXPIRED\"}\n\n")
			_ = controller.Flush()
			return
		}
		if next == 0 {
			if time.Since(ping) > 15*time.Second {
				_ = controller.SetWriteDeadline(time.Now().Add(30 * time.Second))
				if _, err = fmt.Fprint(w, ": keepalive\n\n"); err != nil || controller.Flush() != nil {
					return
				}
				ping = time.Now()
			}
			pause(ctx, 250*time.Millisecond)
			continue
		}
		body, err := json.Marshal(map[string]any{"event_id": id, "instance_ref": instance, "event": event, "payload": json.RawMessage(data)})
		if err != nil {
			return
		}
		cursor := s.eventCursor(binding, next)
		_ = controller.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if _, err = fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", cursor, event, body); err != nil || controller.Flush() != nil {
			return
		}
		seq = next
		ping = time.Now()
	}
}
