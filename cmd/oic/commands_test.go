package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLoginHookIsolated(t *testing.T) {
	root := t.TempDir()
	t.Setenv("APPDATA", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	t.Setenv("HOME", root)
	cfg := filepath.Join(root, "config with spaces.yaml")
	if e := os.WriteFile(cfg, []byte("version: 1\n"), 0600); e != nil {
		t.Fatal(e)
	}
	for _, platform := range []string{"windows", "linux", "darwin"} {
		_, body, e := loginEntry(platform, root, root, filepath.Join(root, "Loom OIC"), cfg)
		if e != nil || !bytes.Contains(body, []byte("config with spaces")) {
			t.Fatal(platform, e)
		}
		if _, _, e = loginEntry(platform, root, root, "oic", "config\nrun"); e == nil {
			t.Fatal(platform)
		}
	}
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("unsupported platform")
	}
	path, _, e := loginEntry(runtime.GOOS, root, root, "oic", cfg)
	if e != nil {
		t.Fatal(e)
	}
	for _, op := range []string{"enable", "enable", "disable", "disable"} {
		var out bytes.Buffer
		if e := run([]string{"autostart", op, "--config", cfg}, &out, &out); e != nil {
			t.Fatal(op, e)
		}
		_, e := os.Stat(path)
		if op == "enable" && e != nil || op == "disable" && !os.IsNotExist(e) {
			t.Fatal(op, e)
		}
	}
	if _, e := os.Stat(cfg); e != nil {
		t.Fatal("config should remain after disabling")
	}
}
func TestUnsupportedFlags(t *testing.T) {
	for _, a := range [][]string{
		{"connect", "--invite", "file", "url"}, {"run", "x", "--dry-run"}, {"search", "file", "--limit", "0"},
		{"app", "stop", "x", "--input", "{}"}, {"config", "get", "--set", "x=y"},
		{"upgrade", "x", "--restart", "--dry-run"}, {"install", "x", "--name", "other"},
		{"install", "x", "--run", "--input", "{}", "--set", "x=y"},
	} {
		var b bytes.Buffer
		if e := run(a, &b, &b); e == nil {
			t.Fatal(a)
		}
	}
}
