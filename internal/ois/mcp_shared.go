package ois

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Session metadata is shared. Cancellation is tied to a unique attempt so
// reuse of an MCP request ID cannot interrupt another in-flight call.
type mcpWork struct {
	Session string `json:"session"`
	Key     string `json:"key"`
	Attempt string `json:"attempt"`
}
type mcpWorkKey struct{}

func (s *Server) openMCP(ctx context.Context, id, deployment, identity string) error {
	store := s.native.store
	r, err := store.DB.ExecContext(ctx, "INSERT INTO loom_ois_mcp(ns,id,deployment,identity) SELECT $1,$2,$3,$4 WHERE (SELECT count(*) FROM loom_ois_mcp WHERE ns=$1)<4096", store.Namespace, id, deployment, identity)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err == nil && n == 0 {
		return errors.New("session limit")
	}
	return err
}
func (s *Server) lookupMCP(ctx context.Context, id string) (*mcpSession, error) {
	store := s.native.store
	sess := &mcpSession{requests: map[string]context.CancelFunc{}}
	var flag int
	err := store.DB.QueryRowContext(ctx, "SELECT deployment,identity,initialized FROM loom_ois_mcp WHERE ns=$1 AND id=$2", store.Namespace, id).Scan(&sess.deployment, &sess.identity, &flag)
	if err != nil {
		return nil, err
	}
	sess.initialized = flag == 1
	return sess, nil
}
func (s *Server) changeMCP(ctx context.Context, id, op, key string) error {
	store := s.native.store
	var err error
	switch op {
	case "initialize":
		_, err = store.DB.ExecContext(ctx, "UPDATE loom_ois_mcp SET initialized=1 WHERE ns=$1 AND id=$2", store.Namespace, id)
	case "cancel":
		_, err = store.DB.ExecContext(ctx, "UPDATE loom_ois_mcp_work SET cancelled=1 WHERE ns=$1 AND sid=$2 AND request_id=$3", store.Namespace, id, key)
	case "delete":
		_, err = store.DB.ExecContext(ctx, "DELETE FROM loom_ois_mcp WHERE ns=$1 AND id=$2", store.Namespace, id)
	}
	return err
}
func (s *Server) claimMCP(ctx context.Context, id, key string) (context.Context, func() (bool, error), error) {
	store := s.native.store
	m := mcpWork{Session: id, Key: key, Attempt: protocol.ID("attempt_")}
	until, _ := ctx.Deadline()
	q := "INSERT INTO loom_ois_mcp_work(ns,sid,request_id,attempt,expires) SELECT $1,$2,$3,$4,$5 WHERE EXISTS(SELECT 1 FROM loom_ois_mcp WHERE ns=$1 AND id=$2 AND initialized=1) ON CONFLICT(ns,sid,request_id) DO UPDATE SET attempt=excluded.attempt,expires=excluded.expires,cancelled=0 WHERE loom_ois_mcp_work.expires<=$6"
	result, err := store.DB.ExecContext(ctx, q, store.Namespace, id, key, m.Attempt, until.UnixMilli(), time.Now().UnixMilli())
	if err != nil {
		return nil, nil, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return nil, nil, errors.New("request ID is already active")
	}
	ctx, stop := s.watchMCP(ctx, m)
	return context.WithValue(ctx, mcpWorkKey{}, m), func() (bool, error) {
		stop()
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		// A channel owner can observe cancellation and return a result before
		// the ingress replica's next poll. Serialize completion with cancellation
		// on the shared attempt. Never consume a replacement with the same ID.
		var cancelled, activeSession int
		err := store.DB.QueryRowContext(cleanup, `DELETE FROM loom_ois_mcp_work
			WHERE ns=$1 AND sid=$2 AND request_id=$3 AND attempt=$4
			RETURNING cancelled, (SELECT count(*) FROM loom_ois_mcp WHERE ns=$1 AND id=$2)`,
			store.Namespace, id, key, m.Attempt).Scan(&cancelled, &activeSession)
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		return cancelled != 0 || activeSession == 0, err
	}, nil
}
func (s *Server) watchMCP(ctx context.Context, m mcpWork) (context.Context, context.CancelFunc) {
	store := s.native.store
	ctx, cancel := context.WithCancel(ctx)
	check := func() bool {
		var n int
		err := store.DB.QueryRowContext(ctx, "SELECT 1 FROM loom_ois_mcp_work w JOIN loom_ois_mcp s ON s.ns=w.ns AND s.id=w.sid WHERE w.ns=$1 AND w.sid=$2 AND w.request_id=$3 AND w.attempt=$4 AND w.cancelled=0", store.Namespace, m.Session, m.Key, m.Attempt).Scan(&n)
		if errors.Is(err, sql.ErrNoRows) || err != nil {
			cancel()
			return false
		}
		return true
	}
	if check() {
		go func() {
			for ctx.Err() == nil {
				pause(ctx, 50*time.Millisecond)
				if !check() {
					return
				}
			}
		}()
	}
	return ctx, cancel
}
