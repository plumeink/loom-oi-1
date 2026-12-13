package ois

import (
	"context"
	"time"
)

// The catalog commit fixed a high-water mark. Later publications are live
// deliveries, even if they arrive before the worker finishes catching up.
// Any replica can resume a page after a restart.
func (s *Server) processReplays(ctx context.Context) {
	store := s.native.store
	for ctx.Err() == nil {
		var slug string
		var after, through int64
		err := store.DB.QueryRowContext(ctx, "SELECT subscription,after_seq,through_seq FROM loom_ois_replay WHERE ns=$1 ORDER BY after_seq,subscription LIMIT 1", store.Namespace).Scan(&slug, &after, &through)
		if err != nil {
			pause(ctx, 250*time.Millisecond)
			continue
		}
		page, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = s.replayPage(page, slug, after, through)
		cancel()
		if err != nil {
			pause(ctx, 250*time.Millisecond)
		}
	}
}

func (s *Server) replayPage(ctx context.Context, slug string, after, through int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshSharedLocked(ctx); err != nil {
		return err
	}
	store := s.native.store
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.lockCatalog(ctx, tx, false); err != nil {
		return err
	}
	// Only one replica can consume this exact page. The page and its
	// delivery jobs commit together or both remain available for retry.
	res, err := tx.ExecContext(ctx, "DELETE FROM loom_ois_replay WHERE ns=$1 AND subscription=$2 AND after_seq=$3", store.Namespace, slug, after)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	sub, ok := s.state.AppSubscriptions[slug]
	if !ok {
		return tx.Commit()
	}
	origin := s.originLocked(sub.Source)
	for count, bytes := 0, 0; after < through && count < 16 && bytes < 1<<20; count++ {
		var seq int64
		var id, raw string
		err := tx.QueryRowContext(ctx, "SELECT seq,event_id,payload FROM loom_ois_events WHERE ns=$1 AND source=$2 AND seq>$3 AND seq<=$4 ORDER BY seq LIMIT 1", store.Namespace, origin, after, through).Scan(&seq, &id, &raw)
		if err != nil {
			return err
		}
		var payload map[string]any
		if err := decodeJSONNumbers([]byte(raw), &payload); err != nil {
			return err
		}
		if err := s.stageWorkerEvent(ctx, tx, slug, sub, id, payload, after, seq); err != nil {
			return err
		}
		after = seq
		bytes += len(raw)
	}
	if after < through {
		if _, err := tx.ExecContext(ctx, "INSERT INTO loom_ois_replay(ns,subscription,after_seq,through_seq) VALUES($1,$2,$3,$4)", store.Namespace, slug, after, through); err != nil {
			return err
		}
	}
	return tx.Commit()
}
