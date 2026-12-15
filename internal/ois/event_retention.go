package ois

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

var errCursorExpired = errors.New("cursor predates retained event history")

type eventReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *Server) checkEventFloor(ctx context.Context, db eventReader, source string, seq int64) error {
	var floor int64
	err := db.QueryRowContext(ctx, "SELECT through_seq FROM loom_ois_event_floor WHERE ns=$1 AND source=$2", s.native.store.Namespace, source).Scan(&floor)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil && seq < floor {
		return errCursorExpired
	}
	return err
}

// Publication allocates consecutive positions in a namespace. Bound all three
// projections by the same window. Core still owns independent dedup and work
// records, including the payload of every already staged delivery.
const historyPage = 128

func (s *Server) maintainEventHistory(ctx context.Context) {
	interval := time.Minute
	for ctx.Err() == nil {
		pause(ctx, interval)
		if ctx.Err() != nil {
			return
		}
		batch, cancel := context.WithTimeout(ctx, 5*time.Second)
		n, err := s.trimEventHistory(batch, s.cfg.Server.EventHistoryLimit)
		cancel()
		interval = time.Minute
		if err != nil && ctx.Err() == nil {
			log.Printf("OIS event retention: %v", err)
		} else if n == historyPage {
			interval = 250 * time.Millisecond
		}
	}
}

func (s *Server) trimEventHistory(ctx context.Context, limit int64) (int64, error) {
	store := s.native.store
	ns := store.Namespace
	var head int64
	err := store.DB.QueryRowContext(ctx, "SELECT seq FROM loom_ois_event_head WHERE ns=$1", ns).Scan(&head)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && head <= limit) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Exclude concurrent subscription admission, replay and other compactors.
	// Restrict the batch to the prefix before every outstanding replay.
	if err := s.lockCatalog(ctx, tx, true); err != nil {
		return 0, err
	}
	var last int64
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM (
        SELECT seq FROM loom_ois_events WHERE ns=$1 AND seq<=$2
        AND seq<=COALESCE((SELECT MIN(after_seq) FROM loom_ois_replay WHERE ns=$1),$2)
        ORDER BY seq LIMIT $3) AS batch`, ns, head-limit, historyPage).Scan(&last)
	if err != nil || last == 0 {
		return 0, err
	}
	for _, q := range []string{
		`INSERT INTO loom_ois_event_floor(ns,source,through_seq)
           SELECT ns,source,MAX(seq) FROM loom_ois_events WHERE ns=$1 AND seq<=$2 GROUP BY ns,source
           ON CONFLICT(ns,source) DO UPDATE SET through_seq=EXCLUDED.through_seq`,
		`DELETE FROM loom_ois_deliveries WHERE ns=$1 AND event_id IN
           (SELECT event_id FROM loom_ois_events WHERE ns=$1 AND seq<=$2)`,
		`DELETE FROM loom_ois_event_names WHERE ns=$1 AND event_ref IN
           (SELECT event_id FROM loom_ois_events WHERE ns=$1 AND seq<=$2)`,
	} {
		if _, err := tx.ExecContext(ctx, q, ns, last); err != nil {
			return 0, err
		}
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM loom_ois_events WHERE ns=$1 AND seq<=$2", ns, last)
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

func (s *Server) eventRetentionStatus(w http.ResponseWriter, r *http.Request) {
	if s.native == nil {
		writeError(w, 503, "", protocol.Err("UNAVAILABLE", "events require Core"))
		return
	}
	store := s.native.store
	var head, through int64
	var pin sql.NullInt64
	err := store.DB.QueryRowContext(r.Context(), `SELECT
        COALESCE((SELECT seq FROM loom_ois_event_head WHERE ns=$1),0),
        COALESCE((SELECT MAX(through_seq) FROM loom_ois_event_floor WHERE ns=$1),0),
        (SELECT MIN(after_seq) FROM loom_ois_replay WHERE ns=$1)`, store.Namespace).Scan(&head, &through, &pin)
	if err != nil {
		writeError(w, 503, "", protocol.Err("UNAVAILABLE", "event positions unavailable"))
		return
	}
	result := map[string]any{"limit": s.cfg.Server.EventHistoryLimit, "head": head, "removed_through": through, "retained": head - through}
	if pin.Valid {
		result["replay_after"] = pin.Int64
	}
	writeJSON(w, 200, result)
}
