package ois

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type workspaceApproval struct {
	InstanceRef string `json:"instance_ref"`
	OldRevision string `json:"old_revision"`
	NewRevision string `json:"new_revision"`
	ReviewID    string `json:"review_id"`
}

type workspaceReview struct {
	workspaceApproval
	InstanceID  string                     `json:"instance_id"`
	Channel     string                     `json:"channel"`
	HostID      string                     `json:"host_id"`
	WorkspaceID string                     `json:"workspace_id"`
	Manager     string                     `json:"manager"`
	DeclaredID  string                     `json:"declared_id"`
	Package     string                     `json:"package"`
	OldMembers  []protocol.PublishedMember `json:"old_members"`
	NewMembers  []protocol.PublishedMember `json:"new_members"`
	Metadata    map[string]any             `json:"metadata"`
	Active      bool                       `json:"active"`
	Confirmable bool                       `json:"confirmable"`
}

// Workspace upgrades may remove permissions. The only additional helper is
// the workspace manager's own non-administrative directory inspection action.
func (r workspaceReview) allowedChange() bool {
	inspect := protocol.PublishedMember{Name: "directory_info", App: r.Manager, Action: "directory_info"}
	previous := make(map[protocol.PublishedMember]bool)
	for _, m := range r.OldMembers {
		previous[m] = true
	}
	hasChild := false
	for _, m := range r.NewMembers {
		if !previous[m] && m != inspect {
			return false
		}
		hasChild = hasChild || m.App != r.Manager
	}
	return hasChild
}

// Reconstruct the candidate from the live registration. The caller cannot
// provide a replacement host, workspace, audience or member list.
func (s *Server) workspaceReviewLocked(channel string) *workspaceReview {
	e := s.state.DeviceEnrollments[channel]
	b := e.Binding
	if b == nil || !e.enabled(s.cfg.DeviceInvites) || e.Policy.Capability != projectCapability || b.Package != "workspace" || b.Revision == "" {
		return nil
	}
	c := s.registeredLocked(channel)
	cfg := s.state.Channels[channel]
	if c == nil || !c.registered || c.hostID != channel || cfg.ExpectedHostID != channel || s.state.HostTokens[channel] == "" ||
		!slices.Contains(cfg.ManagedApps, e.Policy.ManagedApp) {
		return nil
	}
	pub := s.state.Published[b.InstanceRef]
	svc := s.state.Bindings[b.InstanceRef]
	wid, _ := pub.Metadata["workspace_id"].(string)
	if !validID(wid) || b.WorkspaceID != "" && b.WorkspaceID != wid || b.DeclaredID != e.Policy.ManagedApp+"-"+wid || pub.localID(b.InstanceRef) != b.DeclaredID ||
		pub.Package != b.Package || pub.Metadata["binding_revision"] != pub.Revision {
		return nil
	}
	apps := make(map[string]protocol.AppInfo)
	for _, app := range s.snapshots[channel].Apps {
		apps[app.App] = app
	}
	manager := apps[e.Policy.ManagedApp]
	var current protocol.Publication
	for _, p := range manager.Publications {
		if p.ID == b.DeclaredID {
			if current.ID != "" {
				return nil
			}
			current = p
		}
	}
	if !manager.Ready || current.ID == "" || current.Metadata["workspace_id"] != wid || current.Revision != pub.Revision ||
		current.Metadata["binding_revision"] != pub.Revision || current.Metadata["manager_ref"] != manager.App {
		return nil
	}
	id, candidate, binding := aggregatePublication(channel, cfg, manager, current, apps)
	if id != b.DeclaredID || !candidate.sameSource(pub) || !reflect.DeepEqual(binding.Actions, svc.Actions) {
		return nil
	}
	check := deviceEnrollment{Policy: e.Policy}
	if !check.authorize(b.InstanceRef, manager, candidate, current.Members) {
		return nil
	}
	for _, member := range svc.Actions {
		if !s.availableLocked(member.Source) {
			return nil
		}
	}
	review := &workspaceReview{
		workspaceApproval: workspaceApproval{InstanceRef: b.InstanceRef, OldRevision: b.Revision, NewRevision: pub.Revision},
		InstanceID:        s.state.InstanceID, Channel: channel, HostID: pub.Host, WorkspaceID: wid,
		Manager: manager.App, DeclaredID: b.DeclaredID, Package: b.Package, Metadata: pub.Metadata,
		OldMembers: b.Members, NewMembers: current.Members,
	}
	review.Active = pub.EnrollmentSubject == e.Subject && svc.Access.CredentialEnv == e.Policy.ConsumerEnv &&
		b.Revision == pub.Revision && slices.Equal(b.Members, current.Members)
	review.Confirmable = b.Revision != pub.Revision && pub.EnrollmentSubject == "" &&
		svc.Access.CredentialEnv == pairedOnly && review.allowedChange()
	// Revisions come from the publisher. Compare the entire reviewed snapshot
	// as well, even if the publisher reused a revision after a reconnect.
	data, err := json.Marshal([]any{review, e.Policy, e.Subject})
	if err != nil {
		return nil
	}
	review.ReviewID = secretDigest(string(data))
	return review
}

func (s *Server) workspaceBinding(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.Admin.configured() {
		writeError(w, 403, "", protocol.Err("FORBIDDEN", "a configured OIS administrator is required"))
		return
	}
	if !s.approvalAuth(w, r) {
		return
	}
	var confirm workspaceApproval
	if r.Method == http.MethodPost && (readJSON(w, r, &confirm) != nil || confirm.InstanceRef == "" ||
		confirm.OldRevision == "" || confirm.NewRevision == "" || confirm.ReviewID == "") {
		writeError(w, 400, "", protocol.Err("INVALID_REQUEST", "instance_ref, old_revision, new_revision and review_id required"))
		return
	}
	channel := r.PathValue("channel")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.DeviceEnrollments[channel].Binding == nil {
		writeError(w, 404, "", protocol.Err("NOT_FOUND", "channel has no bound invitation"))
		return
	}
	review := s.workspaceReviewLocked(channel)
	if review == nil || r.Method == http.MethodPost && (!review.Confirmable || confirm != review.workspaceApproval) {
		writeError(w, 409, "", protocol.Err("BINDING_CHANGED", "review the current registered workspace and its permissions"))
		return
	}
	if r.Method != http.MethodPost {
		if !writeBoundedJSON(w, 200, review) {
			writeError(w, 413, "", protocol.Err("RESULT_TOO_LARGE", "workspace review too large"))
		}
		return
	}
	next := cloneState(s.state)
	e := next.DeviceEnrollments[channel]
	e.Binding.WorkspaceID = review.WorkspaceID
	e.Binding.Revision = review.NewRevision
	e.Binding.Members = slices.Clone(review.NewMembers)
	pub, svc := next.Published[review.InstanceRef], next.Bindings[review.InstanceRef]
	// As on registration, invalidate grants tied to the replaced instance
	// access. Only the original enrollment's consumer is restored.
	withdraw(&next, review.InstanceRef)
	pub.EnrollmentSubject = e.Subject
	svc.Access.CredentialEnv = e.Policy.ConsumerEnv
	next.Published[review.InstanceRef], next.Bindings[review.InstanceRef] = pub, svc
	owner := s.registeredLocked(channel).ownership
	if err := s.saveCatalogLocked(next, func(ctx context.Context, tx *sql.Tx) error {
		return s.native.store.CheckOwner(ctx, tx, owner)
	}); err != nil {
		writeError(w, 503, "", protocol.Err("UNAVAILABLE", "workspace confirmation not persisted, check the current binding"))
		return
	}
	s.state = next
	writeJSON(w, 200, map[string]any{"instance_ref": review.InstanceRef, "workspace_id": review.WorkspaceID, "revision": review.NewRevision, "active": true})
}
