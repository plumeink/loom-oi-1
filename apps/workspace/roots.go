package workspace

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

const ScopeProtocol = "loom.directory.v1"

type DirectoryPolicy struct {
	Mode        string `json:"mode" yaml:"mode"`
	SubjectKind string `json:"subject_kind,omitempty" yaml:"subject_kind,omitempty"`
}

func (p DirectoryPolicy) valid() bool {
	return p.Mode == "shared" && p.SubjectKind == "" || p.Mode == "per_subject" &&
		(p.SubjectKind == "session" || p.SubjectKind == "agent" || p.SubjectKind == "user")
}
func (d Definition) Private() bool { return d.Policy.Mode == "per_subject" }

func changed() *protocol.Error {
	return protocol.Err("DIRECTORY_CHANGED", "directory record and storage disagree; inspect the Host before continuing")
}

func (s *state) protect(d Definition) {
	if !d.Private() {
		return
	}
	s.Protected = maps.Clone(s.Protected)
	if s.Protected == nil {
		s.Protected = map[string]string{}
	}
	// Retain ownership on project deletion. No new project may expose it.
	s.Protected[d.Root] = d.ID
}

func contains(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && filepath.IsLocal(rel)
}

func candidate(base, rel string) (string, error) {
	if !filepath.IsAbs(base) || rel != "" && !filepath.IsLocal(rel) {
		return "", invalid("invalid project root")
	}
	path, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", invalid("unavailable environment")
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "." || part == "" {
			continue
		}
		if part == ".." {
			return "", invalid("project root cannot traverse parent directories")
		}
		path = filepath.Join(path, part)
		st, e := os.Lstat(path)
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return "", invalid("project root requires real directories")
		}
	}
	return path, nil
}
func (a *App) checkRoots(d Definition) error {
	if len(a.state.Protected) == 0 && !d.Private() {
		return nil
	}
	root, err := candidate(a.config.Environments[d.Environment], d.Directory)
	if err != nil {
		return err
	}
	overlaps := func(other string) bool { return contains(root, other) || contains(other, root) }
	conflict := protocol.Err("ROOT_CONFLICT", "use a dedicated directory outside every shared project and protected tree")
	for other, id := range a.state.Protected {
		if overlaps(other) && !(d.ID == id && d.Private() && d.Root == root && root == other) {
			return conflict
		}
	}
	if d.Private() {
		if overlaps(filepath.Dir(a.path)) {
			return conflict
		}
		for _, project := range a.state.Projects {
			if project.ID == d.ID || project.Private() {
				continue
			}
			path, e := candidate(a.config.Environments[project.Environment], project.Directory)
			if e != nil || overlaps(path) {
				return conflict
			}
		}
	}
	return nil
}

// CheckRoot is also used on restart, when a Host environment may have moved.
func (a *App) CheckRoot(d Definition, path string) error {
	if err := a.checkRoots(d); err != nil {
		return err
	}
	if d.Private() && (path != d.Root || !d.verified()) {
		return changed()
	}
	return nil
}

func reserveRoot(d *Definition, path string) error {
	rows, e := os.ReadDir(path)
	if e != nil || len(rows) > 0 {
		return protocol.Err("ROOT_CONFLICT", "per_subject requires a new empty project root")
	}
	d.Root = path
	d.Seal = directoryID(path)
	if d.Seal == "" {
		return changed()
	}
	return nil
}
func (d Definition) verified() bool {
	return d.Seal != "" && directoryID(d.Root) == d.Seal
}

func directoryID(path string) string {
	st, err := os.Lstat(path)
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(st, actual) {
		return ""
	}
	return fileID(f, actual)
}
