package oic

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// The single-connection v1 fields remain the primary profile. Extra OIS
// deployments have independent credentials, grants and link lifetimes.
type ConnectionConfig struct {
	AppManagement  *AppManagementGrant `yaml:"app_management,omitempty" json:"-"`
	Name           string              `yaml:"name,omitempty" json:"name,omitempty"`
	URL            string              `yaml:"url" json:"url"`
	CredentialFile string              `yaml:"credential_file,omitempty" json:"-"`
	CredentialEnv  string              `yaml:"credential_env,omitempty" json:"-"`
	InstanceID     string              `yaml:"instance_id,omitempty" json:"instance_id,omitempty"`
	CAFile         string              `yaml:"ca_file,omitempty" json:"-"`
	ChannelID      string              `yaml:"channel_id,omitempty" json:"channel_id,omitempty"`
	Management     []string            `yaml:"management_actions,omitempty" json:"management_actions,omitempty"`
	Paused         bool                `yaml:"paused,omitempty" json:"paused,omitempty"`
	Apps           []string            `yaml:"apps,omitempty" json:"apps,omitempty"`
	ConsumerEnv    string              `yaml:"consumer_env,omitempty" json:"-"`
	ConsumerFile   string              `yaml:"consumer_file,omitempty" json:"-"`
	AdminEnv       string              `yaml:"admin_env,omitempty" json:"-"`
}

func (c Config) primary() ConnectionConfig {
	p := c.OIS
	if p.Name == "" {
		p.Name = "default"
	}
	p.ChannelID = c.Channel.ID
	p.Management = c.Management.Actions
	return p
}
func (c Config) profiles() map[string]ConnectionConfig {
	out := maps.Clone(c.Connections)
	if out == nil {
		out = map[string]ConnectionConfig{}
	}
	if !c.LocalOnly {
		p := c.primary()
		out[p.Name] = p
	}
	return out
}
func (c Config) profile(name string) (ConnectionConfig, error) {
	all := c.profiles()
	if name == "" && len(all) == 1 {
		for key := range all {
			name = key
		}
	}
	if p, ok := all[name]; ok {
		return p, nil
	}
	return ConnectionConfig{}, errors.New("select one configured OIS via --connection")
}
func (c *Config) validateProfiles(base string) error {
	seen := map[string]bool{}
	if c.Connections == nil {
		c.Connections = map[string]ConnectionConfig{}
	}
	if _, exists := c.Connections[c.primary().Name]; !c.LocalOnly && exists {
		return errors.New("primary OIS name is already used")
	}
	if !c.LocalOnly && len(c.Connections) > 0 && !projectID.MatchString(c.primary().Name) {
		return errors.New("invalid primary OIS name")
	}
	if len(c.Connections) > 31 {
		return errors.New("too many OIS connections")
	}
	for name, p := range c.profiles() {
		if err := p.validateAppManagement(c.Host.ID); err != nil {
			return err
		}
		if !projectID.MatchString(name) || p.Name != "" && p.Name != name || p.ChannelID == "" {
			return fmt.Errorf("invalid connection %q", name)
		}
		if _, _, err := connectionEndpoint(p.URL, p.CAFile); err != nil {
			return err
		}
		if p.CredentialFile != "" && p.CredentialEnv != "" || p.ConsumerFile != "" && p.ConsumerEnv != "" {
			return errors.New("use one credential reference per purpose")
		}
		if seen[strings.TrimRight(p.URL, "/")] || p.InstanceID != "" && seen[p.InstanceID] {
			return errors.New("duplicate OIS identity or endpoint")
		}
		seen[strings.TrimRight(p.URL, "/")] = true
		if p.InstanceID != "" {
			seen[p.InstanceID] = true
		}
		for _, field := range []*string{&p.CredentialFile, &p.ConsumerFile, &p.CAFile} {
			if *field != "" {
				*field = resolvePath(base, *field)
			}
		}
		if _, extra := c.Connections[name]; extra {
			p.Name = name
			c.Connections[name] = p
		} else {
			c.OIS.ConsumerFile = p.ConsumerFile
		}
	}
	return nil
}

func (p ConnectionConfig) key() string {
	if p.InstanceID != "" {
		return p.InstanceID
	}
	return strings.TrimRight(p.URL, "/")
}
func (p ConnectionConfig) baseURL() string {
	u, _ := url.Parse(p.URL)
	if u == nil {
		return ""
	}
	if u.Scheme == "ws" {
		u.Scheme = "http"
	} else if u.Scheme == "wss" {
		u.Scheme = "https"
	}
	u.Path = strings.TrimSuffix(u.Path, "/api/v1/oic/connect")
	return strings.TrimRight(u.String(), "/")
}

func (p ConnectionConfig) allows(app, action string) bool {
	if app == "oic" {
		return len(p.managementActions()) > 0 && (action == "" || slices.Contains(p.managementActions(), action))
	}
	return len(p.Apps) == 0 || slices.Contains(p.Apps, app)
}
func (p ConnectionConfig) filter(info protocol.AppInfo) (protocol.AppInfo, bool) {
	if !p.allows(info.App, "") {
		return info, false
	}
	if info.App == "oic" {
		info.Actions = slices.DeleteFunc(slices.Clone(info.Actions), func(a protocol.ActionInfo) bool { return !p.allows(info.App, a.Name) })
		svc := *info.Exports
		svc.Actions = slices.Clone(p.managementActions())
		info.Exports = &svc
	}
	info.Publications = slices.DeleteFunc(slices.Clone(info.Publications), func(pub protocol.Publication) bool {
		return slices.ContainsFunc(pub.Members, func(m protocol.PublishedMember) bool { return !p.allows(m.App, m.Action) })
	})
	return info, true
}

type originKey struct{}

func origin(ctx context.Context) *connection { p, _ := ctx.Value(originKey{}).(*connection); return p }
func (h *Host) connectionStatus() map[string]any {
	h.mu.RLock()
	defer h.mu.RUnlock()
	profiles := h.linkConfigLocked().profiles()
	rows := []map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(profiles)) {
		p := profiles[name]
		peer := h.peers[name]
		v := map[string]any{"name": name, "url": p.URL, "instance_id": p.InstanceID, "channel_id": p.ChannelID, "management_actions": p.managementActions(), "paused": p.Paused, "connected": peer != nil, "registered": false}
		if peer != nil {
			v["registered"] = peer.confirmed != nil
			v["published"] = slices.Sorted(maps.Keys(peer.published))
		}
		if msg := h.linkErrors[name]; msg != "" {
			v["error"] = msg
		}
		rows = append(rows, v)
	}
	return map[string]any{"connections": rows, "host": h.config.Host.ID}
}

// A secondary OIS cannot cancel a primary call, collide in worker request
// tables or inherit the access identity of a consumer from another OIS.
func (h *Host) scopedID(p *connection, id string) string {
	if !p.secondary {
		return id
	}
	return "link_" + hashValue([]string{p.profile.key(), id})
}
func (h *Host) receiveInvoke(ctx context.Context, p *connection, f protocol.Frame) protocol.Frame {
	h.mu.RLock()
	allowed := h.peers[p.profile.Name] == p && p.profile.allows(f.App, f.Action)
	h.mu.RUnlock()
	if !allowed || f.CallID == "" || f.Context.AccessIdentity == "" {
		return workerError(f.CallID, "ACCESS_DENIED", "not allowed on this connection")
	}
	id := f.CallID
	var device *worker
	if f.Context.ExecutionGrant != nil || f.ExecutionRoute != nil {
		w, err := h.installGrant(p, f)
		if err != nil {
			return protocol.Frame{Type: "error", CallID: id, Error: err}
		}
		ctx = context.WithValue(ctx, workerPin{}, w)
		if f.ExecutionRoute.Mode == "device" {
			device = w
		}
	}
	f.CallID = h.scopedID(p, id)
	if p.secondary && f.App != "oic" {
		f.Context.AccessIdentity = "connection:" + hashValue(p.profile.key()) + ":" + f.Context.AccessIdentity
	}
	ctx = context.WithValue(ctx, originKey{}, p)
	ctx = context.WithValue(ctx, wireKey{}, id)
	result := h.invoke(ctx, f, p.Formats())
	if result.Error == nil && device != nil {
		p.reportDeviceRelease(f, device, result.Result)
	}
	result.CallID = id
	return result
}

type wireKey struct{}

func ChangeConnection(config, name string, forget bool) error {
	c, path, err := readConfig(config)
	if err != nil {
		return err
	}
	p, ok := c.profiles()[name]
	if !ok {
		return errors.New("unknown OIS connection")
	}
	p.Paused = true
	if _, extra := c.Connections[name]; extra {
		if forget {
			delete(c.Connections, name)
		} else {
			c.Connections[name] = p
		}
	} else if forget {
		c.OIS = ConnectionConfig{}
		c.Channel.ID = ""
		c.LocalOnly = true
		c.Management.Actions = nil
	} else {
		c.OIS.Paused = true
	}
	if err = writeConnection(path, c); err != nil {
		return err
	}
	if forget {
		// Only files minted by pairing are owned by the CLI.
		generated := filepath.Join(c.StateDir, "channel-"+hashValue([]string{p.InstanceID, p.ChannelID})+".key")
		if p.CredentialFile == generated {
			if err = os.Remove(generated); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}
