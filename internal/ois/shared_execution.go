package ois

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// The controlling channel owner admits the operation once. Device relays
// carry only the handle and intent. The receiving replica independently
// checks both owners, the original grant, current policy and current access.
type executionRecord struct {
	Controller, Principal, CredentialEnv, Policy string
	Origin, Device                               storage.Ownership
	Grant                                        protocol.ExecutionGrant
	Route                                        protocol.ExecutionRoute
}

func (s *Server) policyFingerprint(id string) string {
	data, _ := json.Marshal(s.cfg.ExecutionPolicies[id])
	return secretDigest(string(data))
}

func (s *Server) currentPeerLocked(p *connection) bool {
	if p == nil {
		return false
	}
	if live := s.live[p.channel]; live != nil {
		return live == p
	}
	remote := s.remote[p.channel]
	return s.native != nil && remote != nil && p.ownership.Generation != 0 && p.ownership == remote.ownership
}

func (s *Server) admitExecutionLocked(ctx context.Context, op string, x *execution) bool {
	store := s.native.store
	rec := executionRecord{Controller: x.controller, Principal: x.principal, CredentialEnv: x.credentialEnv,
		Policy: s.policyFingerprint(x.controller), Origin: x.origin.ownership, Grant: x.grant, Route: x.route}
	if x.device != nil {
		rec.Device = x.device.ownership
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return false
	}
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		return false
	}
	defer tx.Rollback()
	if s.lockCatalog(ctx, tx, false) != nil || store.CheckOwner(ctx, tx, rec.Origin) != nil || x.device != nil && store.CheckOwner(ctx, tx, rec.Device) != nil {
		return false
	}
	now := time.Now().UnixMilli()
	if _, err = tx.ExecContext(ctx, "DELETE FROM loom_ois_executions WHERE ns=$1 AND expires<$2", store.Namespace, now); err != nil {
		return false
	}
	res, err := tx.ExecContext(ctx, "INSERT INTO loom_ois_executions(ns,operation,generation,intent,expires,stopped,stop_ms,body,report,release_receipt) VALUES($1,$2,$3,$4,$5,$6,0,$7,'{}','') ON CONFLICT DO NOTHING",
		store.Namespace, op, x.grant.ControllerGeneration, x.grant.IntentRevision, max(now, x.grant.ExpiresAtMS)+600000, x.stopped, string(data))
	if err != nil {
		return false
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1 && tx.Commit() == nil
}

func (s *Server) advanceExecutionLocked(ctx context.Context, x *execution) bool {
	store := s.native.store
	result, err := store.DB.ExecContext(ctx, "UPDATE loom_ois_executions SET intent=intent+1 WHERE ns=$1 AND operation=$2 AND generation=$3 AND intent=$4 AND stopped=''",
		store.Namespace, x.grant.OperationID, x.grant.ControllerGeneration, x.grant.IntentRevision)
	if err != nil {
		return false
	}
	n, err := result.RowsAffected()
	return err == nil && n == 1
}

func (s *Server) stopSharedExecution(op string, generation int64, reason string) bool {
	store := s.native.store
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result, err := store.DB.ExecContext(ctx, "UPDATE loom_ois_executions SET stopped=CASE WHEN stopped='' THEN $1 ELSE stopped END,stop_ms=CASE WHEN stop_ms=0 THEN $2 ELSE stop_ms END WHERE ns=$3 AND operation=$4 AND generation=$5",
		reason, time.Now().UnixMilli(), store.Namespace, op, generation)
	if err != nil {
		return false
	}
	n, err := result.RowsAffected()
	return err == nil && n == 1
}

func (s *Server) liveGrantLocked(x *execution, member string) bool {
	store := s.native.store
	ctx, cancel := context.WithTimeout(s.native.ctx, 500*time.Millisecond)
	defer cancel()
	var stop, intent int64
	if store.DB.QueryRowContext(ctx, "SELECT stop_ms,intent FROM loom_ois_executions WHERE ns=$1 AND operation=$2 AND generation=$3",
		store.Namespace, x.grant.OperationID, x.grant.ControllerGeneration).Scan(&stop, &intent) != nil ||
		!store.Current(ctx, x.origin.ownership) || !store.Current(ctx, x.device.ownership) {
		return false
	}
	if member != "" && intent != x.grant.IntentRevision {
		return false
	}
	return stop == 0 || slices.Contains(x.route.ReleaseActions, member) && time.Now().UnixMilli() <= stop+2000
}

func (s *Server) saveExecutionObservationLocked(x *execution, report executionReport, release bool) bool {
	store := s.native.store
	ctx, cancel := context.WithTimeout(s.native.ctx, time.Second)
	defer cancel()
	query := "UPDATE loom_ois_executions SET report=$1 WHERE ns=$2 AND operation=$3 AND generation=$4"
	data, _ := json.Marshal(report)
	if release {
		query = "UPDATE loom_ois_executions SET release_receipt=$1 WHERE ns=$2 AND operation=$3 AND generation=$4"
		data, _ = json.Marshal(x.release)
	}
	res, err := store.DB.ExecContext(ctx, query, string(data), store.Namespace, x.grant.OperationID, x.grant.ControllerGeneration)
	if err != nil {
		return false
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1
}

// The operation can be inspected on any replica. A diagnostic snapshot never
// confers ownership and can never silently bind to a reconnected channel.
func (s *Server) sharedExecutionLocked(ctx context.Context, op string) (*execution, executionReport) {
	var rec executionRecord
	var report executionReport
	var data, stopped, summary, receipt string
	var stop, revision int64
	store := s.native.store
	if store.DB.QueryRowContext(ctx, "SELECT body,stopped,stop_ms,intent,report,release_receipt FROM loom_ois_executions WHERE ns=$1 AND operation=$2",
		store.Namespace, op).Scan(&data, &stopped, &stop, &revision, &summary, &receipt) != nil ||
		json.Unmarshal([]byte(data), &rec) != nil || json.Unmarshal([]byte(summary), &report) != nil || rec.Grant.OperationID != op ||
		rec.Policy != s.policyFingerprint(rec.Controller) {
		return nil, report
	}
	locate := func(channel string, owner storage.Ownership) *connection {
		if p := s.registeredLocked(channel); p != nil && p.ownership == owner {
			return p
		}
		return &connection{channel: channel, ownership: owner}
	}
	x := &execution{controller: rec.Controller, credentialEnv: rec.CredentialEnv, principal: rec.Principal,
		grant: rec.Grant, route: rec.Route, stopped: stopped, origin: locate(rec.Route.Controller.Channel, rec.Origin)}
	for _, src := range rec.Route.Targets {
		x.device = locate(src.Channel, rec.Device)
		break
	}
	if x.device == nil {
		return nil, report
	}
	x.grant.IntentRevision = revision
	if stop == 0 {
		stop = x.grant.ExpiresAtMS
	}
	x.releaseUntil = time.UnixMilli(stop).Add(2 * time.Second)
	if receipt != "" && json.Unmarshal([]byte(receipt), &x.release) != nil {
		return nil, report
	}
	return x, report
}

func (s *Server) deviceExecutionLocked(ctx context.Context, call executionCall, principal string, src Source) *execution {
	current, _ := s.sharedExecutionLocked(ctx, call.Operation)
	if current == nil || current.device != s.live[src.Channel] || current.grant.ControllerGeneration != call.Generation ||
		current.principal != principal || !s.currentPeerLocked(current.origin) {
		return nil
	}
	if current.grant.IntentRevision != call.Intent {
		return current
	}
	existing := s.executions[call.Operation]
	if existing == nil {
		if current.stopped != "" || current.grant.ExpiresAtMS <= time.Now().UnixMilli() || len(s.executions) >= 4096 {
			return nil
		}
		s.executions[call.Operation] = current
		go s.watchExecution(call.Operation, current)
		return current
	}
	if existing.grant.ControllerGeneration != call.Generation || existing.device != current.device || existing.grant.IntentRevision > call.Intent {
		return nil
	}
	existing.grant.IntentRevision = call.Intent
	return existing
}
