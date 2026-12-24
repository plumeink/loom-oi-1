package ois

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/wyw-ai/loom-core/storage"
)

// OIS tables own access policy, publication and device registration. The
// Core namespace is shared by replicas, not with other host applications.
type registration struct {
	SecureDevice bool              `json:"secure_device,omitempty"`
	Snapshot     snapshot          `json:"snapshot"`
	Owner        storage.Ownership `json:"owner"`
}

type sharedConsumerPairing struct {
	DeviceHash string    `json:"device_hash"`
	Code       string    `json:"code"`
	Expires    time.Time `json:"expires"`
	Approved   bool      `json:"approved"`
}

// Keep the poll secret and consumer bearer out of the shared catalog. The
// latter can be derived on any replica after checking the original poll.
func (s *Server) issuedToken(id, device string) string {
	return pairedPrefix + hex.EncodeToString(s.catalogMAC("pair:"+id, []byte(device)))
}
func (s *Server) savePairingLocked() error {
	if s.native == nil {
		return nil
	}
	return s.saveLocked(s.state)
}
func (s *Server) capturePairings(next *persisted) {
	now := time.Now()
	next.HostPairings = map[string]*hostPairing{}
	next.ConsumerPairings = map[string]sharedConsumerPairing{}
	for id, p := range s.hostPairings {
		if now.Before(p.Expires) {
			next.HostPairings[id] = p
		}
	}
	for id, p := range s.pairings {
		if now.Before(p.expires) {
			next.ConsumerPairings[id] = sharedConsumerPairing{p.deviceHash, p.userCode, p.expires, p.issued != ""}
		}
	}
}
func (s *Server) restorePairings(next persisted) {
	s.hostPairings = next.HostPairings
	if s.hostPairings == nil {
		s.hostPairings = map[string]*hostPairing{}
	}
	s.pairings = map[string]*consumerPairing{}
	for id, p := range next.ConsumerPairings {
		active := &consumerPairing{deviceHash: p.DeviceHash, userCode: p.Code, expires: p.Expires}
		if p.Approved {
			active.issued = s.issuedToken(id, p.DeviceHash)
		}
		s.pairings[id] = active
	}
}

func (s *Server) openShared(ctx context.Context) error {
	store := s.native.store
	db := store.DB
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if s.cfg.Core.DatabaseEnv != "" && store.Postgres() {
		if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(703243594620)"); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS loom_ois_catalog(ns TEXT PRIMARY KEY,revision BIGINT NOT NULL,body TEXT NOT NULL,cursor_secret TEXT NOT NULL)")
	if err != nil {
		return err
	}
	for _, q := range []string{
		"CREATE TABLE IF NOT EXISTS loom_ois_executions(ns TEXT NOT NULL,operation TEXT NOT NULL,generation BIGINT NOT NULL,intent BIGINT NOT NULL,expires BIGINT NOT NULL,stopped TEXT NOT NULL,stop_ms BIGINT NOT NULL,body TEXT NOT NULL,report TEXT NOT NULL,release_receipt TEXT NOT NULL,PRIMARY KEY(ns,operation))",
		"CREATE TABLE IF NOT EXISTS loom_ois_instances(ns TEXT NOT NULL,id TEXT NOT NULL,seen BIGINT NOT NULL,PRIMARY KEY(ns,id))",
		"CREATE TABLE IF NOT EXISTS loom_ois_event_names(ns TEXT NOT NULL,original_id TEXT NOT NULL,event_ref TEXT NOT NULL,PRIMARY KEY(ns,original_id,event_ref))",
		"CREATE INDEX IF NOT EXISTS loom_ois_name_ref ON loom_ois_event_names(ns,event_ref)",
		"CREATE TABLE IF NOT EXISTS loom_ois_event_floor(ns TEXT NOT NULL,source TEXT NOT NULL,through_seq BIGINT NOT NULL,PRIMARY KEY(ns,source))",
		"CREATE TABLE IF NOT EXISTS loom_ois_app_calls(ns TEXT NOT NULL,slot TEXT NOT NULL,digest TEXT NOT NULL,PRIMARY KEY(ns,slot))",
		"CREATE TABLE IF NOT EXISTS loom_ois_deliveries(ns TEXT NOT NULL,event_id TEXT NOT NULL,subscription TEXT NOT NULL,revision TEXT NOT NULL,request_id TEXT NOT NULL,code TEXT NOT NULL,PRIMARY KEY(ns,event_id,subscription,revision))",
		"CREATE INDEX IF NOT EXISTS loom_ois_subscription_progress ON loom_ois_deliveries(ns,subscription,event_id)",
		"CREATE TABLE IF NOT EXISTS loom_ois_mcp(ns TEXT NOT NULL,id TEXT NOT NULL,deployment TEXT NOT NULL,identity TEXT NOT NULL,initialized INTEGER NOT NULL DEFAULT 0,PRIMARY KEY(ns,id))",
		"CREATE TABLE IF NOT EXISTS loom_ois_mcp_work(ns TEXT NOT NULL,sid TEXT NOT NULL,request_id TEXT NOT NULL,attempt TEXT NOT NULL,cancelled INTEGER NOT NULL DEFAULT 0,expires BIGINT NOT NULL,PRIMARY KEY(ns,sid,request_id))",
		"CREATE TABLE IF NOT EXISTS loom_ois_event_head(ns TEXT PRIMARY KEY,seq BIGINT NOT NULL)",
		"CREATE TABLE IF NOT EXISTS loom_ois_replay(ns TEXT NOT NULL,subscription TEXT NOT NULL,after_seq BIGINT NOT NULL,through_seq BIGINT NOT NULL,PRIMARY KEY(ns,subscription))",
		"CREATE TABLE IF NOT EXISTS loom_ois_events(ns TEXT NOT NULL,seq BIGINT NOT NULL,source TEXT NOT NULL,event_id TEXT NOT NULL,payload TEXT NOT NULL,PRIMARY KEY(ns,seq))",
		"CREATE INDEX IF NOT EXISTS loom_ois_by_source ON loom_ois_events(ns,source,seq)",
		"CREATE INDEX IF NOT EXISTS loom_ois_event_ref ON loom_ois_events(ns,event_id)",
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	data, err := json.Marshal(s.state)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO loom_ois_catalog(ns,revision,body,cursor_secret) VALUES($1,1,$2,$3) ON CONFLICT DO NOTHING", store.Namespace, string(data), hex.EncodeToString(s.catalogKey[:]))
	if err != nil {
		return err
	}
	var secret string
	if err = tx.QueryRowContext(ctx, "SELECT cursor_secret FROM loom_ois_catalog WHERE ns=$1", store.Namespace).Scan(&secret); err != nil {
		return err
	}
	if n, err := hex.Decode(s.catalogKey[:], []byte(secret)); err != nil || n != len(s.catalogKey) {
		return errors.New("invalid catalog key")
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return s.refreshSharedLocked(ctx)
}

// saveLocked compares the authoritative revision. A stale administrative
// writer cannot replace a newer grant, device identity or deployment definition.
func (s *Server) saveLocked(next persisted) error {
	return s.saveCatalogLocked(next, nil)
}

// A subscription's starting cursor, replay and registration share a commit.
// Publishers lock the same revision for reading before staging live events.
func (s *Server) saveCatalogLocked(next persisted, prepare func(context.Context, *sql.Tx) error) error {
	if s.native == nil {
		return writeState(s.cfg.Server.DataFile, next)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store := s.native.store
	s.capturePairings(&next)
	// A previously exchanged polling secret must not recreate a channel
	// after an administrator has withdrawn the device credential.
	for id, pairing := range next.HostPairings {
		if s.state.HostTokens[pairing.HostID] != "" && next.HostTokens[pairing.HostID] == "" {
			delete(next.HostPairings, id)
		}
	}
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if prepare != nil {
		if err := s.lockCatalog(ctx, tx, true); err != nil {
			return err
		}
		if err := prepare(ctx, tx); err != nil {
			return err
		}
	}
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, "UPDATE loom_ois_catalog SET body=$1,revision=revision+1 WHERE ns=$2 AND revision=$3", string(data), store.Namespace, s.revision)
	if err != nil {
		return err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows != 1 {
		return errors.New("OIS catalog revision changed; reload before retry")
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.revision++
	s.hostPairings = next.HostPairings
	return nil
}

func (s *Server) lockCatalog(ctx context.Context, tx *sql.Tx, write bool) error {
	store := s.native.store
	q := "SELECT revision FROM loom_ois_catalog WHERE ns=$1"
	if store.Postgres() {
		if write {
			q += " FOR UPDATE"
		} else {
			q += " FOR SHARE"
		}
	} else {
		// Both publication and registration write in this transaction.
		// Acquire SQLite's writer lock first to avoid a deferred read
		// snapshot that cannot be upgraded after another replica writes.
		q = "UPDATE loom_ois_catalog SET revision=revision WHERE ns=$1 RETURNING revision"
	}
	var revision int64
	if err := tx.QueryRowContext(ctx, q, store.Namespace).Scan(&revision); err != nil {
		return err
	}
	if revision != s.revision {
		return errors.New("OIS catalog revision changed")
	}
	return nil
}
func (s *Server) refreshSharedLocked(ctx context.Context) error {
	n := s.native
	if n == nil {
		return nil
	}
	store := n.store
	var revision int64
	var contents string
	err := store.DB.QueryRowContext(ctx, "SELECT revision,CASE WHEN revision=$1 THEN '' ELSE body END FROM loom_ois_catalog WHERE ns=$2", s.revision, store.Namespace).Scan(&revision, &contents)
	if err != nil {
		return err
	}
	changed := revision != s.revision
	if changed {
		var next persisted
		if err := decodeJSONNumbers([]byte(contents), &next); err != nil {
			return err
		}
		normalizeState(&next)
		if err := validateState(next, s.cfg.Server); err != nil {
			return err
		}
		for ch, old := range s.state.Channels {
			if c, ok := next.Channels[ch]; !ok || c.ExpectedHostID != old.ExpectedHostID || c.CredentialEnv != old.CredentialEnv || next.HostTokens[ch] != s.state.HostTokens[ch] {
				delete(s.snapshots, ch)
				if live := s.live[ch]; live != nil {
					live.close()
				}
			}
		}
		s.restorePairings(next)
		s.state = next
		s.revision = revision
	}
	remote := map[string]*connection{}
	for channel, reg := range s.state.Registrations {
		if reg.Snapshot.Host.ID != s.state.Channels[channel].ExpectedHostID {
			continue
		}
		s.snapshots[channel] = reg.Snapshot
		if s.live[channel] != nil {
			continue
		}
		if reg.Owner.Generation == 0 {
			if s.sdkPeerLocked(channel) == "" {
				continue
			}
		} else if !store.Current(ctx, reg.Owner) {
			continue
		}
		remote[channel] = &connection{hostID: reg.Snapshot.Host.ID, channel: channel, ownership: reg.Owner, registered: true}
		if s.remote[channel] == nil || s.remote[channel].ownership != reg.Owner {
			changed = true
		}
	}
	changed = changed || len(remote) != len(s.remote)
	s.remote = remote
	if changed {
		s.workspaceChangedLocked()
	}
	return nil
}

// Directory projections must never be used as live sockets for dispatch.
func (s *Server) registeredLocked(ch string) *connection {
	if c := s.live[ch]; c != nil {
		return c
	}
	return s.remote[ch]
}
func (s *Server) directoryLocked() map[string]*connection {
	if len(s.remote) == 0 {
		return s.live
	}
	all := make(map[string]*connection, len(s.live)+len(s.remote))
	for k, v := range s.remote {
		all[k] = v
	}
	for k, v := range s.live {
		all[k] = v
	}
	return all
}
