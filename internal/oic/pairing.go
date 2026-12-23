package oic

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
	"gopkg.in/yaml.v3"
)

// Pairing writes only the selected device connection. Existing package,
// instance, application and environment settings are kept intact.
type PairOptions struct {
	Browse                                   func(string)
	HostID, Name, CAFile, Connection, Invite string
	NonInteractive                           bool
	Progress                                 io.Writer
}

func InitLocal(config, hostID, name string) error {
	if _, e := os.Stat(config); e == nil {
		return nil
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	if hostID == "" {
		hostID = protocol.ID("host-")
	}
	if !projectID.MatchString(hostID) {
		return errors.New("invalid Host ID")
	}
	if name == "" {
		name, _ = os.Hostname()
	}
	c := Config{Version: 1, LocalOnly: true, StateDir: ".oic"}
	c.Host.ID = hostID
	c.Host.Name = name
	b, e := yaml.Marshal(c)
	if e != nil {
		return e
	}
	if e = os.MkdirAll(filepath.Dir(config), 0700); e != nil {
		return e
	}
	f, e := os.OpenFile(config, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	if _, e = f.Write(b); e == nil {
		e = f.Sync()
	}
	if closeErr := f.Close(); e == nil {
		e = closeErr
	}
	return e
}

func pairHTTPClient(caFile string) (*http.Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if caFile != "" {
		cert, err := os.ReadFile(caFile)
		if err != nil {
			return nil, err
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(cert) {
			return nil, errors.New("invalid HTTPS trust root")
		}
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
	}
	return &http.Client{Timeout: 15 * time.Second, Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("pairing redirects are not allowed") }}, nil
}

func pairRequest(ctx context.Context, client *http.Client, endpoint string, in any, out any) (int, error) {
	b, e := json.Marshal(in)
	if e != nil {
		return 0, e
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if e != nil {
		return 0, e
	}
	req.Header.Set("Content-Type", "application/json")
	res, e := client.Do(req)
	if e != nil {
		return 0, e
	}
	defer res.Body.Close()
	if res.StatusCode == 202 {
		return res.StatusCode, nil
	}
	if res.StatusCode != 200 && res.StatusCode != 201 {
		return res.StatusCode, fmt.Errorf("device pairing failed (HTTP %d)", res.StatusCode)
	}
	return res.StatusCode, json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(out)
}

type devicePair struct {
	ID      string    `json:"pairing_id"`
	Code    string    `json:"code"`
	Poll    string    `json:"poll_token"`
	URI     string    `json:"verification_uri"`
	Expires time.Time `json:"expires_at"`
}
type deviceGrant struct {
	HostID   string   `json:"host_id"`
	Channel  string   `json:"channel_id"`
	Token    string   `json:"token"`
	Instance string   `json:"instance_id"`
	Actions  []string `json:"management_actions"`
}

type HostInvitation struct {
	devicePair
	HostID     string `json:"host_id"`
	URL        string `json:"url"`
	InstanceID string `json:"instance_id"`
}

func ReadInvitation(path string) (*HostInvitation, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var invite HostInvitation
	data, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(data) > 65536 || json.Unmarshal(data, &invite) != nil || invite.Poll == "" || !projectID.MatchString(invite.ID) || !projectID.MatchString(invite.HostID) || !invite.Expires.After(time.Now()) {
		return nil, errors.New("invalid or expired invitation")
	}
	invite.URL = strings.TrimRight(invite.URL, "/")
	if err := validEndpoint(invite.URL); err != nil {
		return nil, err
	}
	return &invite, nil
}

func Pair(ctx context.Context, config, raw string, options PairOptions) (bool, error) {
	var invitation *HostInvitation
	if options.Invite != "" {
		var e error
		invitation, e = ReadInvitation(options.Invite)
		if e != nil {
			return false, e
		}
	}
	return pair(ctx, config, raw, options, invitation, false)
}

// Join uses the invitation that was displayed before confirmation. The new
// workspace must not be exposed to other connections or a remote OIC manager.
func (invite *HostInvitation) Join(ctx context.Context, config, name, caFile string) (bool, error) {
	return pair(ctx, config, "", PairOptions{Name: name, CAFile: caFile, NonInteractive: true}, invite, true)
}

func pair(ctx context.Context, config, raw string, options PairOptions, invitation *HostInvitation, workspaceOnly bool) (bool, error) {
	if invitation != nil {
		if !invitation.Expires.After(time.Now()) {
			return false, errors.New("invitation expired")
		}
		if raw != "" || (options.HostID != "" && options.HostID != invitation.HostID) {
			return false, errors.New("invitation already specifies the Host and OIS")
		}
		raw = invitation.URL
		options.HostID = invitation.HostID
	}
	address := strings.TrimRight(raw, "/")
	if e := validEndpoint(address); e != nil {
		return false, e
	}
	if e := InitLocal(config, options.HostID, options.Name); e != nil {
		return false, e
	}
	c, path, e := readConfig(config)
	if e != nil {
		return false, e
	}
	if options.HostID != "" && options.HostID != c.Host.ID {
		return false, errors.New("cannot replace an existing Host identity")
	}
	if workspaceOnly && (c.Host.Name != options.Name || len(c.Connections) > 0 ||
		!c.LocalOnly && c.OIS.URL != address || len(c.Management.Actions) > 0 ||
		c.WorkspaceManager != nil || len(c.AppConfig) > 0 || c.StateDir != filepath.Join(filepath.Dir(path), ".oic")) {
		return false, errors.New("join requires a dedicated OIC configuration or a retry with the same host, name and OIS")
	}
	selected := options.Connection
	if selected != "" && !projectID.MatchString(selected) {
		return false, errors.New("invalid connection name")
	}
	for name, p := range c.profiles() {
		if strings.TrimRight(p.URL, "/") == address {
			if invitation != nil && invitation.InstanceID != "" && p.InstanceID != invitation.InstanceID {
				return false, errors.New("invitation does not match the configured OIS identity")
			}
			if selected != "" && selected != name {
				return false, errors.New("OIS already configured under " + name)
			}
			if err := p.verify(ctx); err != nil {
				return false, err
			}
			if !p.Paused {
				return false, nil
			}
			p.Paused = false
			if _, extra := c.Connections[name]; extra {
				c.Connections[name] = p
			} else {
				c.OIS.Paused = false
			}
			return true, writeConnection(path, c)
		}
		if selected == name {
			return false, errors.New("connection name already used")
		}
	}
	profile := ConnectionConfig{URL: address, Name: selected}
	if selected == "" {
		profile.Name = "default"
		if _, used := c.profiles()["default"]; used {
			profile.Name = "ois-" + hashValue(address)[:10]
		}
	}
	if options.CAFile != "" {
		profile.CAFile, e = filepath.Abs(options.CAFile)
		if e != nil {
			return false, e
		}
	} else if c.LocalOnly {
		profile.CAFile = c.OIS.CAFile
	}
	expected, err := profile.lookup(ctx)
	if err != nil {
		return false, err
	}
	if invitation != nil && invitation.InstanceID != "" && expected != invitation.InstanceID {
		return false, errors.New("invitation does not match the discovered OIS identity")
	}
	for _, p := range c.profiles() {
		if p.InstanceID == expected {
			return false, errors.New("OIS deployment already connected under " + p.Name)
		}
	}
	if e = os.MkdirAll(c.StateDir, 0700); e != nil {
		return false, e
	}
	client, e := pairHTTPClient(profile.CAFile)
	if e != nil {
		return false, e
	}
	defer client.CloseIdleConnections()
	endpoint := address + "/api/v1/host/pairings"
	var p devicePair
	pending := filepath.Join(c.StateDir, "pairing-"+hashValue([]string{address, expected, c.Host.ID})+".json")
	if invitation != nil {
		p = invitation.devicePair
	} else {
		data, e := os.ReadFile(pending)
		if e != nil && !errors.Is(e, os.ErrNotExist) {
			return false, e
		}
		if len(data) > 0 && json.Unmarshal(data, &p) != nil {
			return false, errors.New("invalid pending pairing")
		}
		if p.ID == "" || !time.Now().Before(p.Expires) {
			var fresh devicePair
			if _, e = pairRequest(ctx, client, endpoint, map[string]string{"host_id": c.Host.ID, "name": c.Host.Name}, &fresh); e != nil {
				return false, e
			}
			p = fresh
			if p.ID == "" || p.Code == "" || p.Poll == "" || !p.Expires.After(time.Now()) {
				return false, errors.New("invalid pairing response")
			}
			b, e := json.Marshal(p)
			if e != nil {
				return false, e
			}
			if e = atomicWrite(pending, b); e != nil {
				return false, e
			}
		}
	}
	if options.Progress != nil && invitation == nil {
		if e := json.NewEncoder(options.Progress).Encode(map[string]string{"host_id": c.Host.ID, "pairing_id": p.ID, "verification_uri": p.URI, "code": p.Code}); e != nil {
			return false, e
		}
	}
	if options.Browse != nil && !options.NonInteractive && invitation == nil && p.URI == address+"/host/pair/"+url.PathEscape(p.ID) {
		options.Browse(p.URI)
	}
	var grant deviceGrant
	for {
		status, e := pairRequest(ctx, client, endpoint+"/"+url.PathEscape(p.ID)+"/exchange", map[string]string{"poll_token": p.Poll}, &grant)
		if e != nil {
			return false, e
		}
		if status == 200 {
			break
		}
		if status != 202 {
			return false, errors.New("unexpected pairing state")
		}
		if options.NonInteractive {
			return false, errors.New("pairing requires approval; rerun connect after approval")
		}
		if time.Now().After(p.Expires) {
			return false, errors.New("pairing expired")
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if grant.HostID != c.Host.ID || !projectID.MatchString(grant.Channel) || grant.Instance == "" || strings.TrimSpace(grant.Token) == "" {
		return false, errors.New("unexpected device identity or missing credentials")
	}
	if grant.Instance != expected {
		return false, errors.New("OIS identity changed")
	}
	if workspaceOnly && len(grant.Actions) > 0 {
		return false, errors.New("workspace invitation must not include OIC management actions")
	}
	allowed := managementActions()
	for _, name := range grant.Actions {
		if _, ok := allowed[name]; !ok {
			return false, errors.New("unrecognized granted management action")
		}
	}
	profile.InstanceID = grant.Instance
	profile.CredentialFile = filepath.Join(c.StateDir, "channel-"+hashValue([]string{grant.Instance, grant.Channel})+".key")
	if c.LocalOnly {
		c.OIS = profile
		c.Channel.ID = grant.Channel
		c.Management.Actions = grant.Actions
		c.LocalOnly = false
	} else {
		profile.ChannelID = grant.Channel
		profile.Management = grant.Actions
		c.Connections[profile.Name] = profile
	}
	if err := c.validateProfiles(filepath.Dir(path)); err != nil {
		return false, err
	}
	if err := atomicWrite(profile.CredentialFile, []byte(grant.Token)); err != nil {
		return false, err
	}
	if err := writeConnection(path, c); err != nil {
		return false, err
	}
	if invitation == nil {
		_ = os.Remove(pending)
	}
	return true, nil
}

func writeConnection(path string, c Config) error {
	data, e := os.ReadFile(path)
	if e != nil {
		return e
	}
	// Update only connection fields. Do not rewrite relative package references
	// or erase host extensions unknown to this version of the CLI.
	var doc map[string]any
	if e = yaml.Unmarshal(data, &doc); e != nil {
		return e
	}
	doc["ois"] = c.OIS
	doc["connections"] = c.Connections
	doc["channel"] = c.Channel
	doc["local_only"] = c.LocalOnly
	m, _ := doc["management"].(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	m["actions"] = c.Management.Actions
	doc["management"] = m
	data, e = yaml.Marshal(doc)
	if e != nil {
		return e
	}
	return atomicWrite(path, data)
}
