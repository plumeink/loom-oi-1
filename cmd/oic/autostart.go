package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func loginEntry(platform, home, appdata, exe, config string) (string, []byte, error) {
	if strings.ContainsAny(exe+config, "\x00\n\r\"") {
		return "", nil, errors.New("unsupported path for login hook")
	}
	name := fmt.Sprintf("loom-oic-%x", sha256.Sum256([]byte(config)))[:25]
	var path, body string
	switch platform {
	case "windows":
		if !filepath.IsAbs(appdata) || strings.ContainsAny(exe+config, "%!") {
			return "", nil, errors.New("unsupported Windows startup path")
		}
		path = filepath.Join(appdata, "Microsoft", "Windows", "Start Menu", "Programs", "Startup", name+".cmd")
		body = fmt.Sprintf("@echo off\r\nchcp 65001 >nul\r\n\"%s\" --config \"%s\" start\r\n", exe, config)
	case "linux":
		if !filepath.IsAbs(home) {
			return "", nil, errors.New("missing absolute home")
		}
		if !filepath.IsAbs(appdata) {
			appdata = filepath.Join(home, ".config")
		}
		path = filepath.Join(appdata, "autostart", name+".desktop")
		quote := func(v string) string {
			v = strings.NewReplacer("%", "%%", "$", "\\\\$", "`", "\\\\`", "\\", "\\\\\\\\").Replace(v)
			return "\"" + v + "\""
		}
		body = fmt.Sprintf("[Desktop Entry]\nName=Loom OIC\nType=Application\nExec=%s --config %s start\nTerminal=false\n", quote(exe), quote(config))
	case "darwin":
		path = filepath.Join(home, "Library", "LaunchAgents", name+".plist")
		body = fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>--config</string><string>%s</string><string>start</string><string>--foreground</string></array>
<key>RunAtLoad</key><true/></dict></plist>
`, name, html.EscapeString(exe), html.EscapeString(config))
	default:
		return "", nil, errors.New("login hooks unavailable for this platform")
	}
	return path, []byte(body), nil
}

func (c command) loginHook(out io.Writer) error { return c.setLoginHook(out, false) }
func (c command) setLoginHook(out io.Writer, onlyExisting bool) error {
	if e := c.validateFlags(); e != nil {
		return e
	}
	if len(c.args) != 2 || c.args[1] != "enable" && c.args[1] != "disable" {
		return errors.New("autostart requires enable or disable")
	}
	config, e := filepath.Abs(c.config)
	if e != nil {
		return e
	}
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	home, e := os.UserHomeDir()
	if e != nil {
		return e
	}
	data := os.Getenv("APPDATA")
	if runtime.GOOS == "linux" {
		data = os.Getenv("XDG_CONFIG_HOME")
	}
	path, body, e := loginEntry(runtime.GOOS, home, data, exe, config)
	if e != nil {
		return e
	}
	if st, err := os.Lstat(path); err == nil && !st.Mode().IsRegular() {
		return errors.New("refusing non-file login hook")
	} else if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if onlyExisting {
			return nil
		}
	}
	enable := c.args[1] == "enable"
	if enable {
		if _, err := os.Stat(config); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		f, err := os.CreateTemp(filepath.Dir(path), ".oic-")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		_, err = f.Write(body)
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if err = os.Rename(f.Name(), path); err != nil {
			return err
		}
	} else if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return json.NewEncoder(out).Encode(map[string]any{"enabled": enable, "path": path, "config": config})
}
