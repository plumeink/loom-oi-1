package oic

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// WorkspaceDeclaration is an optional Host-side declaration for a fixed App
// instance. A project label never changes the actual execution directory.
type WorkspaceDeclaration struct {
	Role     string `yaml:"role" json:"role,omitempty"`
	Project  string `yaml:"project" json:"project,omitempty"`
	Disabled bool   `yaml:"disabled" json:"disabled,omitempty"`
}

var projectID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

var rootFields = map[string]string{
	"files": "root", "terminal": "default_cwd", "skills": "workspace",
}

func validateWorkspaceRoles(roles map[string]WorkspaceDeclaration) error {
	for code, entry := range roles {
		if code == "" || (entry.Role != "" && rootFields[entry.Role] == "") ||
			(entry.Project != "" && !projectID.MatchString(entry.Project)) {
			return fmt.Errorf("invalid workspace_roles declaration for %q", code)
		}
	}
	return nil
}

type workspaceBinding struct {
	role protocol.WorkspaceRole
	path string
	dir  os.FileInfo
}

func bindWorkspace(cfg Config, a *loadedApp) *workspaceBinding {
	code := a.spec.definition.App.Code
	local := cfg.WorkspaceRoles[code]
	if local.Disabled || len(a.workers) != 1 || a.workers["root"] == nil {
		return nil
	}
	// A worker declares its role only after validating its local configuration.
	// An operator may declare a legacy worker but cannot change a declared role.
	role := a.workers["root"].workspaceRole
	if role == "" {
		role = local.Role
	}
	field := rootFields[role]
	if field == "" || (local.Role != "" && local.Role != role) {
		return nil
	}
	settings := cfg.AppConfig[code]
	path, _ := settings[field].(string)
	if role == "terminal" && !filepath.IsAbs(path) {
		// Shell resolves its initial directory relative to the worker's cwd.
		path = filepath.Join(a.spec.dir, path)
	}
	if !filepath.IsAbs(path) {
		return nil
	}
	if role == "skills" {
		_, explicitReaders := settings["allowed_callers"]
		allow, specified := settings["allow_managed_workspaces"]
		if (specified && allow != true) || (!specified && explicitReaders) {
			return nil
		}
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil
	}
	dir, err := os.Stat(canonical)
	if err != nil || !dir.IsDir() {
		return nil
	}
	return &workspaceBinding{
		role: protocol.WorkspaceRole{Role: role, RootID: legacyRootID(cfg, canonical), Project: local.Project},
		path: path, dir: dir,
	}
}

func legacyRootID(cfg Config, canonical string) string {
	digest := sha256.Sum256([]byte("loom-oi/workspace/v1\x00" + cfg.Host.ID + "\x00" + cfg.Channel.ID + "\x00" + canonical))
	return hex.EncodeToString(digest[:])
}

// OIS sets this identity only for an authorized managed Service. Check again
// locally so an in-flight invocation cannot land on a newly loaded project.
func acceptWorkspace(binding *workspaceBinding, c protocol.Context) bool {
	scope, managed := strings.CutPrefix(c.AccessIdentity, "workspace:")
	if !managed {
		return (binding == nil || binding.role.WorkspaceID == "") && !strings.HasPrefix(c.AccessIdentity, "workspace-manager:")
	}
	root, identity, ok := strings.Cut(scope, ":")
	if !ok || binding == nil || root != binding.role.RootID {
		return false
	}
	if !isWorkspaceCaller(identity, c.InstanceRef) {
		return false
	}
	dir, err := os.Stat(binding.path)
	return err == nil && os.SameFile(binding.dir, dir)
}

func isWorkspaceCaller(identity, service string) bool {
	parts := strings.SplitN(identity, ":", 3)
	return len(parts) == 3 && parts[1] != "" && parts[2] != "" &&
		((parts[0] == "consumer" && parts[1] == service) || (parts[0] == "paired" && parts[2] == service))
}
