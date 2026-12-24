package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/wyw-ai/loom-oi/internal/protocol"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/servicecmd"
)

type command struct {
	config   string
	args     []string
	flags    map[string]string
	settings map[string]any
}

func parse(args []string) (command, error) {
	c := command{config: "oic.yaml", flags: map[string]string{}, settings: map[string]any{}}
	for i := 0; i < len(args); i++ {
		name := args[i]
		switch name {
		case "--publisher", "--expect-host", "--expect-instance", "--workspace-root", "--delegate", "--limit", "--cursor", "--config", "--connection", "--host-id", "--name", "--invite", "--bundle", "--ca-file", "--request-id", "--input", "--set", "--sha256", "--version", "--registry", "--revision", "--approve-delegation":
			i++
			if i >= len(args) {
				return c, fmt.Errorf("%s needs a value", name)
			}
			value := args[i]
			if value == "" {
				return c, fmt.Errorf("%s requires a nonempty value", name)
			}
			if name == "--limit" {
				n, err := strconv.Atoi(value)
				if err != nil || n < 1 || n > 100 {
					return c, errors.New("--limit must be between 1 and 100")
				}
			}
			if name == "--config" {
				c.config = value
				continue
			}
			if name == "--set" {
				key, v, ok := strings.Cut(value, "=")
				if !ok || key == "" {
					return c, errors.New("--set requires key=value")
				}
				if _, ok := c.settings[key]; ok {
					return c, errors.New("duplicate setting")
				}
				c.settings[key] = v
			} else {
				c.flags[name] = value
			}
		case "--json", "--foreground", "--non-interactive", "--dry-run", "--packages", "--run", "--restart":
			c.flags[name] = "true"
		case "--help", "-h":
			c.args = []string{"help"}
			if slices.Contains(args, "--json") {
				c.flags["--json"] = "true"
			}
			return c, nil
		default:
			if strings.HasPrefix(name, "--") {
				return c, fmt.Errorf("unknown option %s", name)
			}
			c.args = append(c.args, name)
		}
	}
	if len(c.args) == 0 {
		c.args = []string{"help"}
	}
	return c, nil
}
func (c command) validateFlags(allowed ...string) error {
	set := map[string]bool{"--json": true, "--non-interactive": true}
	for _, name := range allowed {
		set[name] = true
	}
	for name := range c.flags {
		if !set[name] {
			return fmt.Errorf("%s not supported for %s", name, c.args[0])
		}
	}
	if len(c.settings) > 0 && !set["--set"] {
		return fmt.Errorf("--set not supported for %s", c.args[0])
	}
	return nil
}
func (c command) body() (map[string]any, error) {
	raw := c.flags["--input"]
	if raw == "" {
		return c.settings, nil
	}
	if len(c.settings) > 0 {
		return nil, errors.New("choose --input or --set")
	}
	var data []byte
	var e error
	switch {
	case raw == "-":
		data, e = io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	case strings.HasPrefix(raw, "@"):
		data, e = os.ReadFile(raw[1:])
	default:
		data = []byte(raw)
	}
	if e != nil {
		return nil, e
	}
	var body map[string]any
	if e = json.Unmarshal(data, &body); e != nil || body == nil {
		return nil, errors.New("expected a JSON object")
	}
	return body, nil
}
func (c command) svc(args []string, w io.Writer) error {
	return servicecmd.Execute("oic", append([]string{"--config", c.config}, args...), newBackend, w)
}
func (c command) running() bool {
	var status bytes.Buffer
	if c.svc([]string{"status"}, &status) != nil {
		return false
	}
	var result struct {
		Running bool `json:"running"`
	}
	return json.Unmarshal(status.Bytes(), &result) == nil && result.Running
}
func (c command) manage(action string, input map[string]any, out io.Writer) error {
	result, e := servicecmd.ManageOIC(c.config, action, input)
	if e != nil {
		return e
	}
	return json.NewEncoder(out).Encode(result)
}
func (c command) activateConnection(changed bool, out io.Writer) error {
	if !c.running() {
		return c.svc([]string{"start"}, out)
	}
	if changed {
		return c.manage("reload_connections", nil, out)
	}
	return c.manage("connections", nil, out)
}
func sourcePath(s string) string {
	if strings.Contains(s, "://") {
		return s
	}
	if _, e := os.Stat(s); e == nil {
		if abs, e := filepath.Abs(s); e == nil {
			return abs
		}
	}
	return s
}

func openApprovalPage(uri string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", uri)
	case "windows":
		cmd = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", uri)
	default:
		cmd = exec.Command("xdg-open", uri)
	}
	if cmd.Start() == nil {
		go cmd.Wait()
	}
}
func run(args []string, out, progress io.Writer) error {
	c, e := parse(args)
	if e != nil {
		return e
	}
	a := c.args
	cmd := a[0]
	f := c.flags
	if cmd == "search" && f["--packages"] == "" {
		return c.consume(out)
	}
	switch cmd {
	case "catalog", "describe", "call", "listen", "subscriptions", "subscribe", "unsubscribe", "request", "cancel":
		return c.consume(out)
	case "autostart":
		return c.loginHook(out)
	case "app-management":
		return c.appManagement(os.Stdin, out, progress)
	case "version", "logs", "doctor":
		if e = c.validateFlags(); e != nil {
			return e
		}
		if len(a) != 1 {
			return errors.New("unexpected argument")
		}
		if cmd == "version" {
			version := "devel"
			if meta, ok := debug.ReadBuildInfo(); ok && meta.Main.Version != "" {
				version = meta.Main.Version
			}
			return json.NewEncoder(out).Encode(map[string]any{"oic": version, "protocol": protocol.Version, "features": []string{"connections", "instances", "bundles", "registry", "events", "catalog", "join", "app-management"}})
		}
		return c.manage(cmd, nil, out)
	case "test", "validate", "reload":
		if len(a) != 2 {
			return fmt.Errorf("%s requires one target", cmd)
		}
		if cmd == "test" {
			if e = c.validateFlags("--input"); e != nil {
				return e
			}
			args, e := c.body()
			if e != nil {
				return e
			}
			return c.manage("test", map[string]any{"ref": a[1], "arguments": args}, out)
		}
		if e = c.validateFlags(); e != nil {
			return e
		}
		if cmd == "validate" {
			obj, e := oic.ValidateManifest(c.config, a[1])
			if e != nil {
				return e
			}
			return json.NewEncoder(out).Encode(obj)
		}
		return c.manage("reload", map[string]any{"instance": a[1]}, out)
	case "help":
		if f["--json"] != "" {
			var buf bytes.Buffer
			if err := run([]string{"help"}, &buf, progress); err != nil {
				return err
			}
			return json.NewEncoder(out).Encode(map[string]any{
				"commands": strings.Split(strings.TrimSpace(buf.String()), "\n"),
				"config":   "oic.yaml", "flags": []string{"--json", "--config <file>", "--connection <name>", "--non-interactive", "--limit <1..100>", "--cursor <value>", "--input <JSON|@file|->"},
				"defaults": map[string]string{"install": "package only; a Bundle may initialize declared instances", "connection": "select explicitly if multiple"},
				"requires": map[string]string{"local": "running OIC for host operations", "remote": "connected OIS and app_consumers.oic grant"},
				"output":   map[string]string{"success": "JSON on stdout", "error": "error.code and error.message on stderr"},
			})
		}
		if e = c.svc([]string{"help"}, out); e != nil {
			return e
		}
		fmt.Fprintln(out, `oic connect <url> [--connection name] [--host-id id] [--name name] [--ca-file pem] [--non-interactive]
oic connect --invite <secret-file> [--ca-file pem] [--connection name]
oic join --invite <secret-file> --bundle <workspace-bundle/bundle.yaml> [--ca-file pem]
oic app-management enable --publisher <name> [--connection <name>] [--delegate <package,bundle:id>] [--workspace-root <folder>] [--expect-host <id>] [--expect-instance <id>] [--restart]
oic app-management disable [--connection <name>] [--expect-host <id>] [--expect-instance <id>] [--restart]
oic trust <url> --sha256 <digest>
oic install <source> [--version <version|latest>] [--sha256 digest] [--dry-run] [--run [--name instance]] [--set key=value ... | --input JSON]
oic packages | inspect <name> | uninstall <name>
oic upgrade <name> [source] [--dry-run | --restart] [--sha256 digest] [--version <version|latest>]
oic upgrade bundle:<id> [source] --set key=value ... [--version <version|latest>] (--dry-run | --sha256 digest --approve-delegation approval [--restart])
oic run <package> [--name instance] [--set key=value]...
oic app inspect|start|stop|restart|configure|remove|logs <instance>
oic validate <app.yaml> | reload <instance> | test <instance.action> --input <JSON>
oic doctor | logs | version | autostart enable|disable
oic config get|update | registries | registry add <name> <url> | registry remove <name>
oic search <keyword> --packages [--registry name]
oic connections | disconnect <connection> | forget <connection>
oic catalog | search <keyword> | describe <instance_ref[.action]> [--connection name]
oic call <instance_ref.action> --input <JSON> [--request-id id] [--connection name]
oic request <id> | cancel <id> | listen <instance_ref.event> [--connection name]
oic subscriptions | subscribe <file> | unsubscribe <id> [--connection name]`)
		return nil
	case "join":
		return c.join(os.Stdin, out, progress)
	case "connect":
		if e = c.validateFlags("--host-id", "--name", "--ca-file", "--connection", "--invite"); e != nil {
			return e
		}
		address := ""
		if len(a) == 2 && f["--invite"] == "" {
			address = a[1]
		} else if len(a) != 1 || f["--invite"] == "" {
			return errors.New("connect requires an OIS URL or --invite <file>")
		}
		changed, e := oic.Pair(context.Background(), c.config, address, oic.PairOptions{Browse: openApprovalPage, Invite: f["--invite"], Connection: f["--connection"], HostID: f["--host-id"], Name: f["--name"], CAFile: f["--ca-file"], NonInteractive: f["--non-interactive"] != "", Progress: progress})
		if e != nil {
			return e
		}
		return c.activateConnection(changed, out)
	case "connections":
		if e = c.validateFlags(); e != nil {
			return e
		}
		if len(a) != 1 {
			return errors.New("unexpected connection argument")
		}
		return c.manage("connections", nil, out)
	case "disconnect", "forget":
		if e = c.validateFlags(); e != nil {
			return e
		}
		if len(a) != 2 {
			return errors.New("select one connection")
		}
		if e = oic.ChangeConnection(c.config, a[1], cmd == "forget"); e != nil {
			return e
		}
		if c.running() {
			return c.manage("reload_connections", nil, out)
		}
		return json.NewEncoder(out).Encode(map[string]string{"connection": a[1], "action": cmd})
	case "start", "restart":
		if e = c.validateFlags("--foreground", "--host-id", "--name"); e != nil {
			return e
		}
		if len(a) != 1 {
			return errors.New("unexpected startup argument")
		}
		if e = oic.InitLocal(c.config, f["--host-id"], f["--name"]); e != nil {
			return e
		}
		if cmd == "restart" && c.running() {
			if e = c.svc([]string{"stop"}, io.Discard); e != nil {
				return e
			}
		}
		launch := []string{"start"}
		if f["--foreground"] != "" {
			launch = append(launch, "--foreground")
		}
		return c.svc(launch, out)
	case "trust":
		if e = c.validateFlags("--sha256"); e != nil {
			return e
		}
		if len(a) != 2 {
			return errors.New("provide one exact source")
		}
		return c.manage("trust", map[string]any{"source": sourcePath(a[1]), "sha256": f["--sha256"]}, out)
	case "install":
		if e = c.validateFlags("--set", "--input", "--run", "--name", "--dry-run", "--sha256", "--version"); e != nil {
			return e
		}
		if len(a) != 2 {
			return errors.New("install requires a package, Bundle or URL")
		}
		if f["--name"] != "" && f["--run"] == "" {
			return errors.New("install --name requires --run")
		}
		if f["--run"] == "" && f["--input"] == "" && len(c.settings) == 0 && f["--dry-run"] == "" && f["--version"] == "" && f["--sha256"] == "" && oic.LegacyWorkspacePackage(c.config, a[1]) {
			return c.svc(a, out)
		}
		body, e := c.body()
		if e != nil {
			return e
		}
		input := map[string]any{"source": sourcePath(a[1]), "sha256": f["--sha256"], "version": f["--version"]}
		if f["--run"] != "" {
			input["instance"] = map[string]any{"name": f["--name"], "config": body}
		} else {
			input["inputs"] = body
		}
		p, e := servicecmd.ManageOIC(c.config, "plan_install", input)
		if e != nil {
			return e
		}
		if f["--dry-run"] != "" {
			return json.NewEncoder(out).Encode(p)
		}
		return c.manage("install_app", map[string]any{"plan_id": p["plan_id"]}, out)
	case "packages", "registries":
		if e = c.validateFlags(); e != nil {
			return e
		}
		if len(a) != 1 {
			return errors.New("unexpected argument")
		}
		action := "list_apps"
		if cmd == "registries" {
			action = "list_registries"
		}
		return c.manage(action, nil, out)
	case "inspect", "upgrade", "uninstall":
		in := map[string]any{}
		if cmd == "upgrade" {
			if e = c.validateFlags("--sha256", "--version", "--dry-run", "--restart", "--set", "--approve-delegation"); e != nil {
				return e
			}
			if len(c.settings) != 0 {
				in["inputs"] = c.settings
			}
			if approval := f["--approve-delegation"]; approval != "" {
				in["approve_delegation"] = approval
			}
			if f["--restart"] != "" {
				if f["--dry-run"] != "" {
					return errors.New("choose --dry-run or --restart")
				}
				in["restart"] = true
			}
			if f["--dry-run"] != "" {
				in["dry_run"] = true
			}
			in["sha256"] = f["--sha256"]
			in["version"] = f["--version"]
			if len(a) == 3 {
				in["source"] = sourcePath(a[2])
				a = a[:2]
			}
		} else if e = c.validateFlags(); e != nil {
			return e
		}
		if len(a) != 2 {
			return errors.New("provide exactly one package")
		}
		in["name"] = a[1]
		return c.manage(cmd+"_app", in, out)
	case "run":
		if e = c.validateFlags("--name", "--set", "--input"); e != nil {
			return e
		}
		if len(a) != 2 {
			return errors.New("run requires a package")
		}
		name := f["--name"]
		if name == "" {
			name = a[1]
		}
		body, e := c.body()
		if e != nil {
			return e
		}
		if _, e = servicecmd.ManageOIC(c.config, "create_instance", map[string]any{"package": a[1], "name": name, "config": body}); e != nil {
			return e
		}
		return c.manage("start_instance", map[string]any{"instance_id": name}, out)
	case "app":
		if len(a) != 3 {
			return errors.New("app requires an operation and instance ID")
		}
		verb := a[1]
		if verb == "configure" {
			if e = c.validateFlags("--set", "--input", "--revision"); e != nil {
				return e
			}
		} else if e = c.validateFlags(); e != nil {
			return e
		}
		in := map[string]any{"instance_id": a[2]}
		switch verb {
		case "logs":
			return c.manage("logs", map[string]any{"instance": a[2]}, out)
		case "inspect":
			return c.manage("inspect_instance", in, out)
		case "start", "stop", "remove":
			return c.manage(verb+"_instance", in, out)
		case "restart":
			if _, e = servicecmd.ManageOIC(c.config, "stop_instance", in); e != nil {
				return e
			}
			return c.manage("start_instance", in, out)
		case "configure":
			view, e := servicecmd.ManageOIC(c.config, "list_instances", nil)
			if e != nil {
				return e
			}
			for _, x := range view["instances"].([]any) {
				obj := x.(map[string]any)
				if obj["name"] != a[2] {
					continue
				}
				patch, e := c.body()
				if e != nil {
					return e
				}
				in["patch"] = patch
				in["expected_revision"] = obj["revision"]
				if f["--revision"] != "" {
					in["expected_revision"] = f["--revision"]
				}
				return c.manage("update_instance", in, out)
			}
			return errors.New("instance not found")
		default:
			return errors.New("unknown app operation")
		}
	case "config":
		if len(a) != 2 && !(len(a) == 3 && a[1] == "get") {
			return errors.New("config requires get or update")
		}
		if a[1] == "get" {
			if e = c.validateFlags(); e != nil {
				return e
			}
			if len(a) == 3 {
				return c.manage("get_config", map[string]any{"section": a[2]}, out)
			}
			return c.manage("get_config", nil, out)
		}
		if a[1] != "update" {
			return errors.New("unknown config operation")
		}
		if e = c.validateFlags("--set", "--input", "--revision"); e != nil {
			return e
		}
		patch, e := c.body()
		if e != nil {
			return e
		}
		revision := f["--revision"]
		if revision == "" {
			obj, e := servicecmd.ManageOIC(c.config, "get_config", nil)
			if e != nil {
				return e
			}
			revision, _ = obj["revision"].(string)
		}
		return c.manage("update_config", map[string]any{"patch": patch, "expected_revision": revision}, out)
	case "registry":
		if e = c.validateFlags(); e != nil {
			return e
		}
		if len(a) == 4 && a[1] == "add" {
			return c.manage("add_registry", map[string]any{"name": a[2], "endpoint": a[3]}, out)
		}
		if len(a) == 3 && a[1] == "remove" {
			return c.manage("remove_registry", map[string]any{"name": a[2]}, out)
		}
		return errors.New("registry requires add <name> <address> or remove <name>")
	case "search":
		if e = c.validateFlags("--packages", "--registry", "--limit", "--cursor"); e != nil {
			return e
		}
		if len(a) != 2 || f["--packages"] == "" {
			return errors.New("use search <keyword> --packages")
		}
		input := map[string]any{"keyword": a[1], "registry": f["--registry"]}
		if s := f["--limit"]; s != "" {
			input["limit"], _ = strconv.Atoi(s)
		}
		if cursor := f["--cursor"]; cursor != "" {
			input["cursor"] = cursor
		}
		return c.manage("search_packages", input, out)
	default:
		if e = c.validateFlags(); e != nil {
			return e
		}
		return c.svc(a, out)
	}
}
