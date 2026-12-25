package ois

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const registryDownloadPrefix = "/api/v1/registry/artifacts/"
const registryDownloadPattern = "GET " + registryDownloadPrefix + "{zip}"

// The directory is an operator-provisioned, read-only projection. A registry
// URL can never select a filesystem path or tell this server to fetch a URL.
type RegistryArtifactsConfig struct {
	Directory string `json:"directory" yaml:"directory"`
	Origin    string `json:"origin" yaml:"origin"`
}

var errRegistryUnavailable = errors.New("unavailable Registry artifact")

func (a *RegistryArtifactsConfig) validate(cfg Config) error {
	origin, err := url.Parse(a.Origin)
	if cfg.DeviceRegistry == nil || cfg.Server.httpsURL() == "" || !filepath.IsAbs(a.Directory) ||
		err != nil || origin.Hostname() == "" || origin.User != nil || origin.Path != "" || origin.RawQuery != "" ||
		origin.Fragment != "" || origin.ForceQuery || (origin.Scheme != "https" && !(origin.Scheme == "http" && (origin.Hostname() == "127.0.0.1" || origin.Hostname() == "::1"))) {
		return errors.New("registry_artifacts requires device_registry, TLS, an absolute directory and an approved local or HTTPS origin")
	}
	return nil
}

type registryAccess map[string][]string

func (a *RegistryArtifactsConfig) access() (registryAccess, error) {
	f, err := os.Open(filepath.Join(a.Directory, "access.json"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 16<<20+1))
	var acl registryAccess
	if err != nil || len(b) > 16<<20 || json.Unmarshal(b, &acl) != nil {
		return nil, errRegistryUnavailable
	}
	return acl, nil
}

func (acl registryAccess) allows(sha, channel string) bool {
	if channel == "" || len(sha) != 64 || strings.ToLower(sha) != sha {
		return false
	}
	if _, err := hex.DecodeString(sha); err != nil {
		return false
	}
	return slices.Contains(acl[sha], "*") || slices.Contains(acl[sha], channel)
}

// Called after the Registry worker returns. Lists, resolution and the final
// download all use the same current allowlist. Unpublished bytes stay private.
func (s *Server) deviceRegistryResult(channel string, result map[string]any) error {
	a := s.cfg.RegistryArtifacts
	if a == nil {
		return nil
	}
	acl, err := a.access()
	if err != nil {
		return err
	}
	for _, k := range []string{"items", "candidates"} {
		if raw, ok := result[k]; ok {
			rows, ok := raw.([]any)
			if !ok {
				return errRegistryUnavailable
			}
			filtered := make([]any, 0, len(rows))
			for _, item := range rows {
				row, _ := item.(map[string]any)
				sha, _ := row["sha256"].(string)
				if acl.allows(sha, channel) {
					filtered = append(filtered, row)
				}
			}
			result[k] = filtered
			return nil
		}
	}
	sha, _ := result["sha256"].(string)
	if !acl.allows(sha, channel) || result["url"] != a.Origin+"/"+sha+".zip" {
		return errRegistryUnavailable
	}
	result["url"] = strings.TrimRight(s.cfg.Server.httpsURL(), "/") + registryDownloadPrefix + sha + ".zip"
	return nil
}

func (s *Server) registryDownload(w http.ResponseWriter, r *http.Request) {
	a := s.cfg.RegistryArtifacts
	channel, host := r.Header.Get("Loom-Channel-ID"), r.Header.Get("Loom-Host-ID")
	bearer := token(r)
	s.mu.RLock()
	allowed := a != nil && r.TLS != nil && r.URL.RawQuery == "" && bearer != "" && host != "" &&
		s.state.InstanceID != "" && r.Header.Get("Loom-Expected-Instance") == s.state.InstanceID &&
		s.state.Channels[channel].ExpectedHostID == host &&
		(s.state.HostTokens[channel] != "" || s.state.Channels[channel].CredentialEnv != "") &&
		s.hostMatchesLocked(channel, bearer) && s.deviceRegistryLocked(channel, host) != nil
	s.mu.RUnlock()
	if !allowed {
		http.Error(w, "forbidden", 403)
		return
	}
	file := r.PathValue("zip")
	sha, ok := strings.CutSuffix(file, ".zip")
	acl, err := a.access()
	if err != nil || !ok || !acl.allows(sha, channel) {
		http.NotFound(w, r)
		return
	}
	path := filepath.Join(a.Directory, file)
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() < 1 || st.Size() > 1<<30 {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(st, actual) {
		http.NotFound(w, r)
		return
	}
	sum := sha256.New()
	if n, err := io.Copy(sum, f); err != nil || n != st.Size() || hex.EncodeToString(sum.Sum(nil)) != sha {
		http.NotFound(w, r)
		return
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment")
	http.ServeContent(w, r, file, st.ModTime(), f)
}
