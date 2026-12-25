package oic

import (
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
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Config binds exactly one logical device channel. Credential is evaluated
// after checking the pinned OIS identity, once per dial. Leave it nil only
// when connecting to a server deliberately configured for anonymous access.
type Config struct {
	URL, HostID, ChannelID string
	CAFile, InstanceID     string
	Credential             func(context.Context) (string, error)
	// OnDisconnect receives failed attempts and interrupted sessions.
	OnDisconnect func(error)
}

// Run reconnects until the caller cancels ctx. After every successful bind,
// serve registers current applications and calls Session.Serve. All state,
// callbacks and pending requests belong to a single session. Run never retries
// a business request. Returning nil from serve stops the loop.
func Run(ctx context.Context, c Config, serve func(context.Context, *Session) error) error {
	if serve == nil {
		return errors.New("session callback required")
	}
	if err := c.validate(); err != nil {
		return err
	}
	for ctx.Err() == nil {
		link, err := Dial(ctx, c)
		if err == nil {
			err = func() error { defer link.Close(); return serve(ctx, link) }()
			if err == nil {
				return nil
			}
		}
		if ctx.Err() != nil {
			break
		}
		if c.OnDisconnect != nil {
			c.OnDisconnect(err)
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	return ctx.Err()
}
func (c Config) validate() error {
	if c.HostID == "" || c.ChannelID == "" {
		return errors.New("host and channel IDs are required")
	}
	_, _, err := Endpoint(c.URL, c.CAFile)
	return err
}

// Verify the expected deployment before exposing any credential.
func (c Config) verify(ctx context.Context, endpoint string, tc *tls.Config) error {
	if c.InstanceID == "" {
		return nil
	}
	u, _ := url.Parse(endpoint)
	if u.Scheme == "wss" {
		u.Scheme = "https"
	} else {
		u.Scheme = "http"
	}
	u.Path = strings.TrimSuffix(u.Path, "/api/v1/oic/connect")
	address := strings.TrimRight(u.String(), "/") + "/.well-known/loom-oi"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	// net/http may set ALPN to h2 during identity verification. The WebSocket
	// upgrade below requires its own HTTP/1.1 handshake on the same origin.
	tr.TLSClientConfig = tc.Clone()
	client := http.Client{Transport: tr, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var info struct {
		Product  string
		Instance string `json:"instance_id"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 65536)).Decode(&info) != nil || info.Product != "loom-oi" || info.Instance != c.InstanceID {
		return errors.New("OIS deployment identity changed, reconnect after verification")
	}
	return nil
}

// Dial binds, negotiates result formats and returns one authenticated session.
// The caller must call Close or Serve and keep ctx alive for this connection.
func Dial(ctx context.Context, c Config) (*Session, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	endpoint, tc, err := DialConfig(c.URL, c.CAFile)
	if err != nil {
		return nil, err
	}
	if err = c.verify(ctx, endpoint, tc); err != nil {
		return nil, err
	}
	headers := make(http.Header)
	if c.InstanceID != "" {
		headers.Set("Loom-Expected-Instance", c.InstanceID)
	}
	if c.Credential != nil {
		token, e := c.Credential(ctx)
		if e != nil {
			return nil, e
		}
		if strings.TrimSpace(token) == "" || strings.ContainsAny(token, "\n\r") {
			return nil, errors.New("invalid OIC credential")
		}
		headers.Set("Authorization", "Bearer "+token)
	}
	dialer := websocket.Dialer{Proxy: http.ProxyFromEnvironment, HandshakeTimeout: 10 * time.Second, TLSClientConfig: tc}
	ws, response, err := dialer.DialContext(ctx, endpoint, headers)
	if response != nil && response.Body != nil {
		response.Body.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("OIS connection: %w", err)
	}
	link := &Session{ws: ws, done: make(chan struct{}), host: c.HostID}
	ws.SetReadLimit(protocol.MaxFrameBytes)
	go func() {
		select {
		case <-ctx.Done():
			link.Close()
		case <-link.done:
		}
	}()
	if err = link.bind(c.ChannelID); err != nil {
		link.Close()
		return nil, err
	}
	return link, nil
}

func (s *Session) bind(channel string) error {
	_ = s.ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	if err := s.send(Frame{Type: "bind", Protocol: Version, ResultFormats: []string{FormatJSON, FormatContent}, HostID: s.host, ChannelID: channel}); err != nil {
		return err
	}
	first, err := readFrame(s.ws)
	if err != nil {
		return err
	}
	if first.Type != "bound" {
		if first.Error != nil {
			return first.Error
		}
		return fmt.Errorf("OIS did not accept channel binding")
	}
	if first.Protocol != 0 && first.Protocol != Version {
		return fmt.Errorf("OIS did not negotiate protocol %d", Version)
	}
	if (first.HostID != "" && first.HostID != s.host) || (first.ChannelID != "" && first.ChannelID != channel) {
		return fmt.Errorf("OIS bound a different Host or channel")
	}
	s.formats = protocol.NegotiateFormats(first.ResultFormats)
	if len(s.formats) == 0 {
		return protocol.Err("RESULT_FORMAT_UNSUPPORTED", "no common result format")
	}
	return nil
}

// Endpoint normalizes a WS/WSS endpoint without reading certificates.
func Endpoint(rawURL, caFile string) (string, bool, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", false, err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", false, fmt.Errorf("ois.url must use HTTP, HTTPS, WS or WSS")
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false, fmt.Errorf("ois.url must be an absolute endpoint without credentials, query or fragment")
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/api/v1/oic/connect"
	}
	secure := u.Scheme == "wss"
	if !secure && caFile != "" {
		return "", false, fmt.Errorf("ois.ca_file is only valid with HTTPS/WSS; remove it when using HTTP/WS")
	}
	return u.String(), secure, nil
}

// DialConfig loads the optional trusted CA, retaining system roots.
func DialConfig(rawURL, caFile string) (string, *tls.Config, error) {
	endpoint, secure, e := Endpoint(rawURL, caFile)
	if e != nil || !secure {
		return endpoint, nil, e
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		roots, e := x509.SystemCertPool()
		if e != nil {
			roots = x509.NewCertPool()
		}
		pem, e := os.ReadFile(caFile)
		if e != nil {
			return "", nil, e
		}
		if !roots.AppendCertsFromPEM(pem) {
			return "", nil, fmt.Errorf("ois.ca_file contains no certificates")
		}
		tc.RootCAs = roots
	}
	return endpoint, tc, nil
}
