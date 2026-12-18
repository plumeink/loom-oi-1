package main

import (
	"reflect"
	"testing"

	"github.com/wyw-ai/loom-oi/apps/workspace"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func TestPublicationIsBindingMetadataOnly(t *testing.T) {
	m := manager{name: "manager"}
	d := workspace.Definition{
		ID: "w1", Root: "/protected", Seal: "private-seal", Generation: "gen1",
		Selection: workspace.Selection{
			Name: "Design", Alias: "design", Directory: "private/path", Environment: "private-zone",
			Policy: workspace.DirectoryPolicy{Mode: "per_subject", SubjectKind: "session"},
			WebDAV: &workspace.WebDAV{Profile: "private-profile"},
		},
	}
	members := []protocol.PublishedMember{{Name: "find_files", Action: "find_files", App: "private-worker"}}
	revision, meta := m.publicationMetadata(d, d.Root, members)
	want := map[string]any{
		"capabilities": []string{"loom.workspace.v1"}, "workspace_id": "w1", "manager_service": "manager",
		"alias": "design", "name": "Design", "binding_revision": revision,
		"directory_policy": d.Policy, "subject_kind": "session",
	}
	if len(revision) != 64 || !reflect.DeepEqual(meta, want) {
		t.Fatal("unexpected workspace discovery fields or binding revision")
	}
	d.Name = "Renamed"
	if again, _ := m.publicationMetadata(d, d.Root, members); again != revision {
		t.Fatal("display-only change invalidated binding")
	}
	if changed, _ := m.publicationMetadata(d, "/other", members); changed == revision {
		t.Fatal("new root retained stale binding")
	}
	members[0].App = "replacement"
	if changed, _ := m.publicationMetadata(d, d.Root, members); changed == revision {
		t.Fatal("replacement member retained stale binding")
	}
	d.Policy = workspace.DirectoryPolicy{Mode: "shared"}
	if _, shared := m.publicationMetadata(d, d.Root, members); shared["subject_kind"] != nil {
		t.Fatal("shared workspace was attributed to a subject")
	}
}
