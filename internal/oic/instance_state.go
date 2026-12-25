package oic

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
)

// Only a verified package's startup contract can opt in. Never infer a
// directory from an Action's input fields, or accept a path from metadata.
func requiresInstanceState(spec *appSpec) bool {
	if v, ok := spec.definition.Metadata["state_dir"]; ok {
		return v == true
	}
	f, err := os.OpenInRoot(spec.dir, "contract/schemas.json")
	if err != nil {
		return false
	}
	defer f.Close()
	var schema struct {
		Defs struct {
			Config struct {
				Required []string `json:"required"`
			} `json:"config"`
		} `json:"$defs"`
	}
	dec := json.NewDecoder(io.LimitReader(f, 1<<20))
	return dec.Decode(&schema) == nil && slices.Contains(schema.Defs.Config.Required, "state_dir")
}

// Preserve local settings. A new release keeps its state, but neither a
// different package nor a different owner can acquire it by reusing a name.
func (h *Host) instancePrivateDir(i deviceInstance, spec *appSpec, settings map[string]any) string {
	if _, configured := settings["state_dir"]; configured || !requiresInstanceState(spec) {
		return ""
	}
	id := hashValue([]string{i.Owner, i.Package, i.Name})
	dir := filepath.Join(h.StateDir(), "private-instances", id[:32])
	settings["state_dir"] = dir
	return dir
}
