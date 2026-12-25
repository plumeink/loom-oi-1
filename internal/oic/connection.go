package oic

import (
	"context"
	"crypto/tls"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"

	"github.com/wyw-ai/loom-oi/internal/protocol"
	sdk "github.com/wyw-ai/loom-oi/sdk/oic"
)

type connection struct {
	localRoutes sync.Map
	executions  executionStore
	*sdk.Session
	profile   ConnectionConfig
	registry  *protocol.DeviceRegistry // current registration, protected by Host.mu
	secondary bool
	confirmed map[string]appSnapshot
	published map[string]string
	notify    chan struct{}
	listeners sync.Map
}

func (h *Host) Run(ctx context.Context) error {
	h.mu.Lock()
	if h.started || h.closed {
		h.mu.Unlock()
		return fmt.Errorf("Host can only be run once")
	}
	h.started = true
	h.mu.Unlock()
	go func() {
		select {
		case <-ctx.Done():
			h.cancel()
		case <-h.ctx.Done():
		}
	}()
	defer h.Close(context.Background())
	h.restore()
	var links sync.WaitGroup
	running := map[string]context.CancelFunc{}
	profiles := map[string]ConnectionConfig{}
	reconcile := func(c Config) error {
		if c.StateDir != h.StateDir() || c.Host.ID != h.config.Host.ID {
			return fmt.Errorf("host identity or state path changed; restart required")
		}
		next := c.profiles()
		h.mu.Lock()
		if err := h.setupManagement(c); err != nil {
			h.mu.Unlock()
			return err
		}
		h.liveConfig = &c
		for name, cancel := range running {
			if reflect.DeepEqual(next[name], profiles[name]) {
				continue
			}
			cancel()
			delete(h.peers, name)
			delete(h.linkErrors, name)
			delete(running, name)
		}
		h.refreshRegisteredLocked()
		h.mu.Unlock()
		profiles = next
		for name, p := range next {
			if p.Paused || running[name] != nil {
				continue
			}
			link, cancel := context.WithCancel(h.ctx)
			running[name] = cancel
			_, secondary := c.Connections[name]
			links.Add(1)
			go func() { defer links.Done(); h.reconnect(link, p, secondary) }()
		}
		return nil
	}
	if e := reconcile(h.config); e != nil {
		return e
	}
	for {
		select {
		case done := <-h.reloadLinks:
			c, _, e := readConfig(h.configPath)
			if e == nil {
				e = reconcile(c)
			}
			done <- e
		case <-h.ctx.Done():
			links.Wait()
			return nil
		}
	}
}
func (h *Host) reconnect(ctx context.Context, p ConnectionConfig, secondary bool) {
	c := h.transport(p)
	c.OnDisconnect = func(err error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if ctx.Err() == nil {
			h.linkErrors[p.Name] = err.Error()
			h.lastError = err.Error()
		}
	}
	_ = sdk.Run(ctx, c, func(ctx context.Context, link *sdk.Session) error {
		return h.serveLink(ctx, &connection{Session: link, profile: p, secondary: secondary, notify: make(chan struct{})})
	})
}

func connectionEndpoint(rawURL, caFile string) (string, bool, error) {
	return sdk.Endpoint(rawURL, caFile)
}
func (h *Host) dialConfig() (string, *tls.Config, error) {
	return sdk.DialConfig(h.config.OIS.URL, h.config.OIS.CAFile)
}

func (h *Host) transport(p ConnectionConfig) sdk.Config {
	c := sdk.Config{URL: p.URL, HostID: h.config.Host.ID, ChannelID: p.ChannelID, CAFile: p.CAFile, InstanceID: p.InstanceID}
	if p.CredentialFile != "" || p.CredentialEnv != "" {
		c.Credential = func(context.Context) (string, error) {
			if p.CredentialFile != "" {
				b, err := os.ReadFile(p.CredentialFile)
				if err != nil || strings.TrimSpace(string(b)) == "" {
					return "", fmt.Errorf("missing OIC connection credential")
				}
				return strings.TrimSpace(string(b)), nil
			}
			token := os.Getenv(p.CredentialEnv)
			if strings.TrimSpace(token) == "" {
				return "", fmt.Errorf("configured OIC credential environment variable %s is not set or empty", p.CredentialEnv)
			}
			return token, nil
		}
	}
	return c
}

func (h *Host) connect() error {
	profile := h.config.primary()
	link, e := sdk.Dial(h.ctx, h.transport(profile))
	if e != nil {
		return e
	}
	defer link.Close()
	return h.serveLink(h.ctx, &connection{Session: link, profile: profile, notify: make(chan struct{})})
}

func (h *Host) serveLink(ctx context.Context, p *connection) error {
	defer p.executions.close()
	name := p.profile.Name
	h.mu.Lock()
	if h.closed || ctx.Err() != nil {
		h.mu.Unlock()
		return context.Canceled
	}
	h.peers[name] = p
	delete(h.linkErrors, name)
	if len(h.linkErrors) == 0 {
		h.lastError = ""
	}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		if h.peers[name] == p {
			delete(h.peers, name)
			h.refreshRegisteredLocked()
		}
		h.mu.Unlock()
	}()
	h.publishRegistration()
	return p.Serve(ctx, sdk.Handlers{
		Revoke: p.executions.revoke,
		Invoke: func(ctx context.Context, f protocol.Frame) protocol.Frame { return h.receiveInvoke(ctx, p, f) },
		Event:  func(ctx context.Context, f protocol.Frame) protocol.Frame { return h.dispatchEvent(ctx, p, f) },
	})
}
