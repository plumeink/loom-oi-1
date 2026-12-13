package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wyw-ai/loom-oi/internal/ois"
	"github.com/wyw-ai/loom-oi/internal/protocol"
	"github.com/wyw-ai/loom-oi/internal/servicecmd"
	"gopkg.in/yaml.v3"
)

var commands = []string{"init", "start", "stop", "restart", "status", "logs", "doctor", "version", "help", "get", "describe", "apply", "delete", "invite", "approve", "reject", "revoke", "trace"}
var writable = []string{"channels", "tools", "vmcps", "services", "subscriptions"}
var resources = []string{"hosts", "channels", "apps", "actions", "events", "services", "subscriptions", "app-subscriptions", "grants", "pairings", "requests", "instances", "tools", "vmcps"}

type options struct {
	config string
	args   []string
	flags  map[string]string
}

func parseCLI(argv []string) (options, error) {
	o := options{config: "ois.yaml", flags: map[string]string{}}
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		switch a {
		case "--config", "--input", "--output", "-f", "--limit", "--cursor":
			i++
			if i == len(argv) || argv[i] == "" {
				return o, fmt.Errorf("%s requires a value", a)
			}
			if a == "--config" {
				o.config = argv[i]
			} else {
				o.flags[a] = argv[i]
			}
		case "--json", "--foreground", "--non-interactive", "--dry-run":
			o.flags[a] = "true"
		case "--help", "-h":
			o.args = []string{"help"}
			return o, nil
		default:
			if strings.HasPrefix(a, "-") {
				return o, fmt.Errorf("unknown option %s", a)
			}
			o.args = append(o.args, a)
		}
	}
	if len(o.args) == 0 {
		o.args = []string{"help"}
	}
	cmd := o.args[0]
	if !slices.Contains(commands, cmd) {
		return o, fmt.Errorf("unknown OIS command %q", cmd)
	}
	for f := range o.flags {
		allowed := map[string][]string{
			"--foreground": {"start", "restart"}, "-f": {"apply"}, "--limit": {"get", "logs"},
			"--cursor": {"get"},
			"--input":  {"approve", "invite"}, "--output": {"invite"}, "--dry-run": {"apply", "delete"},
		}[f]
		if allowed != nil && !slices.Contains(allowed, cmd) {
			return o, fmt.Errorf("unsupported %s for %s", f, cmd)
		}
	}
	need := map[string]int{"get": 1, "describe": 2, "delete": 2, "approve": 1, "reject": 1, "revoke": 1, "trace": 1}[cmd]
	if len(o.args) != need+1 && !(cmd == "doctor" && len(o.args) == 3) {
		return o, fmt.Errorf("unexpected arguments for ois %s", cmd)
	}
	if o.flags["--cursor"] != "" && o.args[1] != "app-subscriptions" {
		return o, errors.New("--cursor requires get app-subscriptions")
	}
	return o, nil
}

func runCLI(argv []string) int {
	o, err := parseCLI(argv)
	if err == nil {
		err = o.run(os.Stdout)
	}
	if err == nil {
		return 0
	}
	if slices.Contains(argv, "--json") {
		_ = json.NewEncoder(os.Stderr).Encode(map[string]any{"error": map[string]string{"code": "OIS_CLI_ERROR", "message": err.Error()}})
	} else {
		fmt.Fprintln(os.Stderr, err)
	}
	return 1
}

func (o options) run(out io.Writer) error {
	cmd := o.args[0]
	write := json.NewEncoder(out).Encode
	switch cmd {
	case "help":
		if o.flags["--json"] != "" {
			return write(map[string]any{"commands": commands, "resources": resources, "writable": writable})
		}
		_, err := fmt.Fprintln(out, `ois [--config ois.yaml] init|start [--foreground]|stop|restart|status|logs|doctor|version
ois get <resource> | describe <resource> <id> | doctor <resource> <id>
ois get app-subscriptions [--limit 1..200] [--cursor <id>] | delete app-subscriptions <id> [--dry-run]
ois apply -f <file> | delete <resource> <id> [--dry-run]
ois invite --input @host.json --output <secret-file>
ois approve <pairing-id> --input @approval.json | reject <pairing-id>
ois revoke <grant-id> | trace <request-id-or-event-id>
Definitions use {kind: services|channels|subscriptions, id: ..., spec: {...}}.
All commands support --json. Pass --input - to read from stdin.`)
		return err
	case "version":
		version := "dev"
		if b, ok := debug.ReadBuildInfo(); ok {
			version = b.Main.Version
		}
		return write(map[string]any{"product": "ois", "version": version, "protocol": protocol.Version})
	case "init":
		created, err := ois.Initialize(o.config)
		if err != nil {
			return err
		}
		return write(map[string]any{"config": o.config, "created": created})
	case "start", "stop", "status", "restart":
		if cmd == "start" && filepath.Base(o.config) == "ois.yaml" {
			if _, err := os.Lstat(o.config); os.IsNotExist(err) {
				if _, err = ois.Initialize(o.config); err != nil {
					return err
				}
			}
		}
		lifecycle := func(cmd string, w io.Writer) error {
			args := []string{"--config", o.config, cmd}
			if cmd == "start" && o.flags["--foreground"] != "" {
				args = append(args, "--foreground")
			}
			return servicecmd.Execute("ois", args, newBackend, w)
		}
		if cmd == "restart" {
			if err := lifecycle("stop", io.Discard); err != nil {
				return err
			}
			cmd = "start"
		}
		return lifecycle(cmd, out)
	}
	cfg, err := ois.ReadConfig(o.config)
	if err != nil {
		return err
	}
	limit := 0
	if n := o.flags["--limit"]; n != "" {
		limit, err = strconv.Atoi(n)
		if err != nil || limit < 1 || limit > 200 {
			return errors.New("--limit must be 1..200")
		}
	}
	if cmd == "logs" {
		dir := cfg.StateDir
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(filepath.Dir(o.config), dir)
		}
		file, err := os.Open(filepath.Join(dir, "ois.log"))
		if err != nil {
			return err
		}
		defer file.Close()
		if st, err := file.Stat(); err == nil && st.Size() > 1<<20 {
			if _, err = file.Seek(-(1 << 20), io.SeekEnd); err != nil {
				return err
			}
		}
		b, err := io.ReadAll(io.LimitReader(file, 1<<20))
		if err != nil {
			return err
		}
		if limit == 0 {
			limit = 100
		}
		lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
		lines = lines[max(0, len(lines)-limit):]
		if o.flags["--json"] != "" {
			return write(map[string]any{"lines": lines})
		}
		_, err = fmt.Fprintln(out, strings.Join(lines, "\n"))
		return err
	}
	client, err := management(cfg)
	if err != nil {
		return err
	}
	var result any
	switch cmd {
	case "get", "describe", "doctor", "delete":
		if cmd == "doctor" && len(o.args) == 1 {
			health, err := client.request("GET", "/api/v1/status", nil)
			if err != nil {
				return err
			}
			return write(map[string]any{"status": health, "core": cfg.Core != nil, "redis": cfg.Core != nil && !cfg.Core.Local, "management": client.token != "", "url": client.base})
		}
		kind := o.args[1]
		if !slices.Contains(resources, kind) {
			return errors.New("unsupported resource")
		}
		method, path := "GET", "/api/v1/"+kind
		if kind == "grants" {
			path = "/api/v1/consumer/grants"
		}
		if len(o.args) > 2 {
			id := o.args[2]
			if !safeID(id) {
				return errors.New("invalid resource ID")
			}
			if cmd == "delete" {
				if !slices.Contains(writable, kind) && kind != "app-subscriptions" {
					return errors.New("read-only resource")
				}
				method = "DELETE"
			}
			if slices.Contains([]string{"apps", "actions", "events", "grants"}, kind) {
				return client.member(out, path, kind, id)
			}
			path += "/" + url.PathEscape(id)
		}
		q := url.Values{}
		if o.flags["--dry-run"] != "" {
			q.Set("dry_run", "true")
		}
		if limit > 0 {
			q.Set("limit", strconv.Itoa(limit))
		}
		if cursor := o.flags["--cursor"]; cursor != "" {
			q.Set("cursor", cursor)
		}
		if len(q) != 0 {
			path += "?" + q.Encode()
		}
		result, err = client.request(method, path, nil)
		if limit > 0 && err == nil {
			if data, ok := result.(map[string]any); ok {
				for _, name := range []string{"items", "grants"} {
					if rows, ok := data[name].([]any); ok && len(rows) > limit {
						data[name] = rows[:limit]
						data["truncated"] = true
					}
				}
			}
		}
	case "apply":
		body, err := input("@" + o.flags["-f"])
		if err != nil {
			return err
		}
		kind, _ := body["kind"].(string)
		id, _ := body["id"].(string)
		spec, ok := body["spec"].(map[string]any)
		if !slices.Contains(writable, kind) || !safeID(id) || !ok {
			return errors.New("expected kind, id and spec for a writable resource")
		}
		path := "/api/v1/" + kind + "/" + url.PathEscape(id)
		if o.flags["--dry-run"] != "" {
			path += "?dry_run=true"
		}
		result, err = client.request("PUT", path, spec)
		if err != nil {
			return err
		}
	case "trace", "approve", "reject", "revoke":
		id := o.args[1]
		if !safeID(id) {
			return errors.New("invalid ID")
		}
		id = url.PathEscape(id)
		switch cmd {
		case "trace":
			result, err = client.request("GET", "/api/v1/requests/"+id, nil)
			if errors.Is(err, errNotFound) {
				result, err = client.request("GET", "/api/v1/events/"+id, nil)
			}
		case "revoke":
			result, err = client.request("DELETE", "/api/v1/consumer/grants/"+id, nil)
		default:
			path := "/api/v1/host/pairings/" + id + "/" + cmd
			if strings.HasPrefix(id, "pair_") {
				path = "/pair/" + id + "/" + cmd
			}
			var data map[string]any
			if cmd == "approve" {
				data, err = input(o.flags["--input"])
				if err != nil {
					return err
				}
			}
			result, err = client.request("POST", path, data)
		}
	case "invite":
		return client.invite(out, o.flags["--input"], o.flags["--output"])
	}
	if err != nil {
		return err
	}
	return write(result)
}

func safeID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\\?#")
}
func input(raw string) (map[string]any, error) {
	if raw == "" || raw == "@" {
		return nil, errors.New("input is required")
	}
	var b []byte
	var err error
	switch {
	case raw == "-" || raw == "@-":
		b, err = io.ReadAll(io.LimitReader(os.Stdin, protocol.MaxFrameBytes+1))
	case strings.HasPrefix(raw, "@"):
		b, err = os.ReadFile(raw[1:])
	default:
		b = []byte(raw)
	}
	if err != nil {
		return nil, err
	}
	var data map[string]any
	if len(b) > protocol.MaxFrameBytes || yaml.Unmarshal(b, &data) != nil || data == nil {
		return nil, errors.New("expected one JSON or YAML object")
	}
	return data, nil
}

type apiClient struct{ base, token string }

func management(cfg ois.Config) (apiClient, error) {
	base := cfg.Server.PublicURL
	if cfg.Server.HTTPS != nil {
		base = cfg.Server.HTTPS.PublicURL
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" && u.Hostname() != "localhost" && !net.ParseIP(u.Hostname()).IsLoopback() {
		return apiClient{}, errors.New("management requires HTTPS or a loopback URL")
	}
	token := os.Getenv(cfg.Admin.TokenEnv)
	file := cfg.Admin.TokenFile
	if file == "" && cfg.Admin.TokenEnv == "" {
		file = cfg.Server.DataFile + ".pairing-key"
	}
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil && cfg.Admin.TokenFile != "" {
			return apiClient{}, err
		}
		token = strings.TrimSpace(string(b))
	}
	return apiClient{base, token}, nil
}

var errNotFound = errors.New("resource not found")

func (c apiClient) request(method, path string, body any) (any, error) {
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequest(method, c.base+path, &buf)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	client := http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode == 204 {
		return map[string]any{"deleted": true}, nil
	}
	if res.StatusCode == 404 {
		return nil, errNotFound
	}
	dec := json.NewDecoder(io.LimitReader(res.Body, 16<<20))
	dec.UseNumber()
	var data map[string]any
	if err = dec.Decode(&data); err != nil {
		return nil, fmt.Errorf("invalid management response (%d)", res.StatusCode)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		issue, _ := data["error"].(map[string]any)
		return nil, fmt.Errorf("OIS %d: %v %v", res.StatusCode, issue["code"], issue["message"])
	}
	return data, nil
}
func (c apiClient) member(w io.Writer, path, kind, id string) error {
	data, err := c.request("GET", path, nil)
	if err != nil {
		return err
	}
	view, _ := data.(map[string]any)
	field := "items"
	if kind == "grants" {
		field = "grants"
	}
	rows, _ := view[field].([]any)
	for _, raw := range rows {
		item, _ := raw.(map[string]any)
		name := fmt.Sprint(item["channel"], ".", item["app"])
		if kind == "actions" {
			name += "." + fmt.Sprint(item["action"])
		}
		if kind == "events" {
			event, _ := item["event"].(map[string]any)
			name += "." + fmt.Sprint(event["name"])
		}
		if kind == "grants" {
			name, _ = item["id"].(string)
		}
		if id == name {
			return json.NewEncoder(w).Encode(item)
		}
	}
	return errNotFound
}
func (c apiClient) invite(out io.Writer, raw, path string) error {
	if path == "" {
		return errors.New("invite requires --output <new secret file>")
	}
	data, err := input(raw)
	if err != nil {
		return err
	}
	host, _ := data["host_id"].(string)
	if !safeID(host) {
		return errors.New("host_id is required")
	}
	f, err := ois.CreateSecretFile(path)
	if err != nil {
		return err
	}
	saved := false
	defer func() {
		if !saved {
			f.Close()
			os.Remove(path)
		}
	}()
	pending, err := c.request("POST", "/api/v1/host/pairings", map[string]any{"host_id": host, "name": data["name"]})
	if err != nil {
		return err
	}
	p := pending.(map[string]any)
	id, _ := p["pairing_id"].(string)
	if !safeID(id) {
		return errors.New("invalid pairing response")
	}
	delete(data, "name")
	delete(data, "host_id")
	data["code"] = p["code"]
	if _, err = c.request("POST", "/api/v1/host/pairings/"+id+"/approve", data); err != nil {
		return err
	}
	if err = json.NewEncoder(f).Encode(map[string]any{"url": c.base, "host_id": host, "pairing_id": id, "poll_token": p["poll_token"], "expires_at": p["expires_at"]}); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	saved = true
	return json.NewEncoder(out).Encode(map[string]any{"path": path, "host_id": host, "pairing_id": id, "expires_at": p["expires_at"]})
}
