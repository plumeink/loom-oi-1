package ois

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/protocol"
	"gopkg.in/yaml.v3"
)

type ServerConfig struct {
	Listen              string       `yaml:"listen" json:"listen"`
	HostLoopbackPeer    string       `yaml:"host_loopback_peer,omitempty" json:"host_loopback_peer,omitempty"`
	PublicURL           string       `yaml:"public_url" json:"public_url"`
	TLSCert             string       `yaml:"tls_cert" json:"tls_cert"`
	TLSKey              string       `yaml:"tls_key" json:"tls_key"`
	HTTPS               *HTTPSConfig `yaml:"https,omitempty" json:"https,omitempty"`
	DataFile            string       `yaml:"data_file" json:"data_file"`
	AllowedOrigins      []string     `yaml:"allowed_origins" json:"allowed_origins"`
	RequestTimeoutMS    int          `yaml:"request_timeout_ms" json:"request_timeout_ms"`
	EventHistoryLimit   int64        `yaml:"event_history_limit,omitempty" json:"event_history_limit,omitempty"`
	HeartbeatIntervalMS int          `yaml:"heartbeat_interval_ms" json:"heartbeat_interval_ms"`
	HeartbeatTimeoutMS  int          `yaml:"heartbeat_timeout_ms" json:"heartbeat_timeout_ms"`
}

// HTTPS adds a TLS listener alongside the default HTTP listener. The legacy
// tls_cert/tls_key fields instead make the root listener HTTPS-only.
type HTTPSConfig struct {
	Listen    string `yaml:"listen" json:"listen"`
	PublicURL string `yaml:"public_url" json:"public_url"`
	CertFile  string `yaml:"cert_file" json:"cert_file"`
	KeyFile   string `yaml:"key_file" json:"key_file"`
}

type AdminConfig struct {
	TokenEnv  string `yaml:"token_env" json:"token_env"`
	TokenFile string `yaml:"token_file,omitempty" json:"token_file,omitempty"`
}

type RegistrySource struct {
	Channel       string `yaml:"channel" json:"channel"`
	App           string `yaml:"app" json:"app"`
	CredentialEnv string `yaml:"credential_env" json:"credential_env"`
}

type Config struct {
	InstanceGrants    []InstanceGrant               `yaml:"instance_grants,omitempty" json:"instance_grants,omitempty"`
	RegistryArtifacts *RegistryArtifactsConfig      `yaml:"registry_artifacts,omitempty" json:"registry_artifacts,omitempty"`
	DeviceRegistry    *RegistrySource               `yaml:"device_registry,omitempty" json:"device_registry,omitempty"`
	DeviceInvites     *DeviceInviteConfig           `yaml:"device_invites,omitempty" json:"device_invites,omitempty"`
	ExecutionPolicies map[string]ExecutionPolicy    `yaml:"execution_policies,omitempty" json:"execution_policies,omitempty"`
	Subscriptions     map[string]ActionSubscription `yaml:"subscriptions,omitempty" json:"subscriptions,omitempty"`
	Core              *CoreConfig                   `yaml:"core,omitempty" json:"core,omitempty"`
	Version           int                           `yaml:"version" json:"version"`
	StateDir          string                        `yaml:"state_dir" json:"state_dir"`
	Server            ServerConfig                  `yaml:"server" json:"server"`
	Admin             AdminConfig                   `yaml:"admin" json:"admin"`
	Channels          map[string]Channel            `yaml:"channels" json:"channels"`
	Workspaces        WorkspaceConfig               `yaml:"workspaces,omitempty" json:"workspaces,omitempty"`
}

type Channel struct {
	ManagedApps             []string               `json:"managed_apps,omitempty" yaml:"managed_apps,omitempty"`
	DelegateActions         []string               `yaml:"delegate_actions,omitempty" json:"delegate_actions,omitempty"`
	AppConsumers            map[string]AppConsumer `yaml:"app_consumers,omitempty" json:"app_consumers,omitempty"`
	ManagementActions       []string               `yaml:"management_actions,omitempty" json:"management_actions,omitempty"`
	ManagementCredentialEnv string                 `yaml:"management_credential_env,omitempty" json:"management_credential_env,omitempty"`
	ProjectCredentialEnv    string                 `yaml:"project_credential_env,omitempty" json:"project_credential_env,omitempty"`
	Description             string                 `yaml:"description" json:"description"`
	ExpectedHostID          string                 `yaml:"expected_host_id" json:"expected_host_id"`
	CredentialEnv           string                 `yaml:"credential_env" json:"credential_env"`
}

type Source = protocol.Source
type AppConsumer struct {
	LocalActions  []string          `yaml:"local_actions,omitempty" json:"local_actions,omitempty"`
	CredentialEnv string            `yaml:"credential_env" json:"credential_env"`
	Credentials   map[string]string `yaml:"credentials,omitempty" json:"credentials,omitempty"`
	Instances     []string          `yaml:"instances" json:"instances"`
}

type Access struct {
	CredentialEnv string `yaml:"credential_env" json:"credential_env"`
	RequireHTTPS  bool   `yaml:"require_https" json:"require_https"`
}

type persisted struct {
	DeviceEnrollments     map[string]deviceEnrollment      `json:"device_enrollments,omitempty"`
	HostPairings          map[string]*hostPairing          `json:"pending_devices,omitempty"`
	ConsumerPairings      map[string]sharedConsumerPairing `json:"pending_consumers,omitempty"`
	AppSubscriptions      map[string]appSubscription       `json:"app_subscriptions,omitempty"`
	Subscriptions         map[string]ActionSubscription    `json:"subscriptions,omitempty"`
	Registrations         map[string]registration          `json:"registrations,omitempty"`
	HostTokens            map[string]string                `json:"host_token_hashes,omitempty"`
	Published             map[string]hostPublication       `json:"host_publications,omitempty"`
	Version               int                              `json:"version"`
	InstanceID            string                           `json:"instance_id"`
	ConsumerGrants        map[string]consumerGrant         `json:"consumer_grants,omitempty"`
	Channels              map[string]Channel               `json:"channels"`
	Bindings              map[string]instanceBinding       `json:"bindings"`
	WorkspaceHosts        map[string]string                `json:"workspace_hosts,omitempty"`
	WorkspacePublications map[string]workspacePublication  `json:"workspace_publications,omitempty"`
	WorkspaceSources      map[string]string                `json:"workspace_sources,omitempty"`
}

var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func validID(s string) bool { return identifier.MatchString(s) }

func loadConfig(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	d := yaml.NewDecoder(strings.NewReader(string(b)))
	d.KnownFields(true)
	if err := d.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("read OIS configuration: %w", err)
	}
	if cfg.Version == 0 {
		cfg.Version = 1
	}
	if cfg.Version != 1 {
		return cfg, fmt.Errorf("unsupported configuration version %d", cfg.Version)
	}
	if cfg.Server.Listen == "" {
		cfg.Server.Listen = ":25100"
	}
	if peer := cfg.Server.HostLoopbackPeer; peer != "" {
		ip := net.ParseIP(peer)
		if ip == nil || ip.IsUnspecified() || ip.IsMulticast() {
			return cfg, fmt.Errorf("server.host_loopback_peer must be one exact unicast IP address")
		}
		cfg.Server.HostLoopbackPeer = ip.String()
	}
	if cfg.StateDir == "" {
		cfg.StateDir = ".ois"
	}
	if cfg.Server.DataFile == "" {
		cfg.Server.DataFile = "data/ois-state.json"
	}
	if cfg.Server.RequestTimeoutMS == 0 {
		cfg.Server.RequestTimeoutMS = 60000
	}
	if cfg.Server.EventHistoryLimit < 0 {
		return cfg, fmt.Errorf("server.event_history_limit must be positive")
	}
	if cfg.Server.EventHistoryLimit == 0 {
		cfg.Server.EventHistoryLimit = 100000
	}
	if cfg.Server.HeartbeatIntervalMS == 0 {
		cfg.Server.HeartbeatIntervalMS = 10000
	}
	if cfg.Server.HeartbeatTimeoutMS == 0 {
		cfg.Server.HeartbeatTimeoutMS = 30000
	}
	if cfg.Server.RequestTimeoutMS < 1 || cfg.Server.HeartbeatIntervalMS < 1 || cfg.Server.HeartbeatTimeoutMS <= cfg.Server.HeartbeatIntervalMS {
		return cfg, fmt.Errorf("invalid request or heartbeat timing")
	}
	if cfg.Admin.TokenEnv != "" && os.Getenv(cfg.Admin.TokenEnv) == "" {
		return cfg, fmt.Errorf("admin.token_env must name a nonempty environment variable")
	}
	legacy := cfg.Server.TLSCert != "" || cfg.Server.TLSKey != ""
	if legacy && cfg.Server.HTTPS != nil {
		return cfg, fmt.Errorf("server.https cannot be combined with legacy tls_cert/tls_key")
	}
	if legacy && (cfg.Server.TLSCert == "" || cfg.Server.TLSKey == "") {
		return cfg, fmt.Errorf("legacy TLS requires both tls_cert and tls_key")
	}
	scheme := "http"
	if legacy {
		scheme = "https"
	}
	if err := configurePublicURL(&cfg.Server.PublicURL, scheme, cfg.Server.Listen); err != nil {
		return cfg, fmt.Errorf("server.public_url: %w", err)
	}
	if secure := cfg.Server.HTTPS; secure != nil {
		if secure.Listen == "" {
			secure.Listen = ":25101"
		}
		if secure.CertFile == "" || secure.KeyFile == "" {
			return cfg, fmt.Errorf("server.https requires cert_file and key_file")
		}
		if secure.Listen == cfg.Server.Listen {
			return cfg, fmt.Errorf("HTTP and HTTPS listeners must use different addresses")
		}
		if err := configurePublicURL(&secure.PublicURL, "https", secure.Listen); err != nil {
			return cfg, fmt.Errorf("server.https.public_url: %w", err)
		}
	}
	base, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return cfg, err
	}
	paths := []*string{&cfg.Server.DataFile, &cfg.Server.TLSCert, &cfg.Server.TLSKey, &cfg.Admin.TokenFile}
	if cfg.Server.HTTPS != nil {
		paths = append(paths, &cfg.Server.HTTPS.CertFile, &cfg.Server.HTTPS.KeyFile)
	}
	for _, field := range paths {
		if *field != "" && !filepath.IsAbs(*field) {
			*field = filepath.Join(base, *field)
		}
	}
	if cfg.Admin.TokenFile != "" {
		if cfg.Admin.TokenEnv != "" || cfg.Admin.token() == "" {
			return cfg, fmt.Errorf("admin.token_file must be readable and exclusive with token_env")
		}
	}
	if cfg.DeviceInvites != nil {
		if err := cfg.DeviceInvites.validate(cfg.Admin); err != nil {
			return cfg, err
		}
	}
	if cfg.RegistryArtifacts != nil {
		if err := cfg.RegistryArtifacts.validate(cfg); err != nil {
			return cfg, err
		}
	}
	if source := cfg.DeviceRegistry; source != nil && (!validID(source.Channel) || !validID(source.App) || !validID(source.CredentialEnv)) {
		return cfg, fmt.Errorf("device_registry requires channel, app and credential_env")
	}
	if err := cfg.validateInstanceGrants(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// ReadConfig reads deployment metadata without creating state or starting workers.
func ReadConfig(path string) (Config, error) { return loadConfig(path) }

func (cfg AdminConfig) configured() bool { return cfg.TokenFile != "" || cfg.TokenEnv != "" }
func (cfg AdminConfig) token() string {
	if cfg.TokenFile != "" {
		value, err := os.ReadFile(cfg.TokenFile)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(value))
	}
	return os.Getenv(cfg.TokenEnv)
}

func configurePublicURL(value *string, scheme, listen string) error {
	*value = strings.TrimRight(*value, "/")
	if *value == "" {
		host, port, err := net.SplitHostPort(listen)
		if err != nil {
			return fmt.Errorf("invalid listen address: %w", err)
		}
		if host == "" || host == "0.0.0.0" || host == "::" {
			host = "localhost"
		}
		*value = scheme + "://" + net.JoinHostPort(host, port)
	}
	u, err := url.Parse(*value)
	if err != nil || u.Scheme != scheme || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("must be an absolute %s origin without credentials, path, query or fragment", scheme)
	}
	return nil
}

func (c ServerConfig) httpsURL() string {
	if c.HTTPS != nil {
		return c.HTTPS.PublicURL
	}
	if c.TLSCert != "" && c.TLSKey != "" {
		return c.PublicURL
	}
	return ""
}

func validateState(st persisted, server ServerConfig) error {
	if st.Version != 3 {
		return fmt.Errorf("unsupported persisted configuration version")
	}
	for id, ch := range st.Channels {
		if !validID(id) || !validID(ch.ExpectedHostID) {
			return fmt.Errorf("channel requires a valid ID and expected_host_id")
		}
	}
	for id, svc := range st.Bindings {
		if st.Published[id].Channel == "" && st.WorkspaceHosts[id] == "" {
			return fmt.Errorf("binding %s has no registered instance", id)
		}
		if err := validateBinding(id, svc, st.Channels, server); err != nil {
			return err
		}
	}
	for id, sub := range st.Subscriptions {
		if !validID(id) || !sub.valid() {
			return fmt.Errorf("invalid event subscription %q", id)
		}
	}
	for id, host := range st.WorkspaceHosts {
		svc, exists := st.Bindings[id]
		if !exists || !validID(host) || svc.Access.CredentialEnv == "" {
			return fmt.Errorf("invalid managed workspace instance %q", id)
		}
	}
	for id, pub := range st.WorkspacePublications {
		if st.WorkspaceHosts[id] == "" || !validID(pub.Channel) || (pub.WorkspaceID != "" && !validID(pub.WorkspaceID)) {
			return fmt.Errorf("invalid workspace publication %q", id)
		}
	}
	return nil
}

func normalizeState(st *persisted) {
	if st.AppSubscriptions == nil {
		st.AppSubscriptions = map[string]appSubscription{}
	}
	if st.Subscriptions == nil {
		st.Subscriptions = map[string]ActionSubscription{}
	}
	if st.HostTokens == nil {
		st.HostTokens = map[string]string{}
	}
	if st.Published == nil {
		st.Published = map[string]hostPublication{}
	}
	if st.Channels == nil {
		st.Channels = make(map[string]Channel)
	}
	if st.Bindings == nil {
		st.Bindings = make(map[string]instanceBinding)
	}

}

func loadState(cfg Config) (persisted, error) {
	b, err := os.ReadFile(cfg.Server.DataFile)
	var st persisted
	bootstrap := os.IsNotExist(err)
	if err == nil {
		if err = decodeJSONNumbers(b, &st); err != nil {
			return st, fmt.Errorf("read persistent OIS state: %w", err)
		}
	} else if bootstrap {
		st = persisted{Version: 3, Channels: cfg.Channels, Subscriptions: cfg.Subscriptions}
	} else {
		return st, err
	}
	normalizeState(&st)
	assignID := st.InstanceID == ""
	if assignID {
		st.InstanceID = protocol.ID("ois_")
	}
	if err := validateState(st, cfg.Server); err != nil {
		return st, err
	}
	if bootstrap || assignID {
		err = writeState(cfg.Server.DataFile, st)
	}
	return st, err
}

func writeState(path string, st persisted) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".ois-state-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp, path)
}

func cloneState(st persisted) persisted {
	b, _ := json.Marshal(st)
	var next persisted
	_ = decodeJSONNumbers(b, &next)
	normalizeState(&next)
	return next
}

func decodeJSONNumbers(data []byte, value any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := d.Decode(value); err != nil {
		return err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return fmt.Errorf("expected one JSON value")
	}
	return nil
}
