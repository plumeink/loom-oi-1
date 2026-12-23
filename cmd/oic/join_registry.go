package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/servicecmd"
)

// A site can ship a small installer descriptor instead of embedding a stale
// workspace tree. Only the authenticated invitation determines the origin.
type registryJoin struct {
	Version   int    `json:"registry_join"`
	Publisher string `json:"publisher"`
	CodeMode  bool   `json:"offer_code_mode"`
}

func readJoinSource(path string) (*registryJoin, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields["registry_join"] == nil {
		return nil, nil
	}
	var d registryJoin
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&d) != nil || d.Version != 1 || !regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$").MatchString(d.Publisher) {
		return nil, errors.New("无效的工作区 Registry 安装清单")
	}
	return &d, nil
}

func (c command) joinedRegistry(invite *oic.HostInvitation) (string, error) {
	if invite.InstanceID == "" {
		return "", errors.New("Registry 安装需要包含 OIS 身份的邀请")
	}
	for end := time.Now().Add(25 * time.Second); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
		r, err := servicecmd.ManageOIC(c.config, "list_registries", nil)
		if err != nil {
			return "", err
		}
		automatic, _ := r["automatic"].(map[string]any)
		urls, _ := r["registries"].(map[string]any)
		for name, view := range automatic {
			info, _ := view.(map[string]any)
			if info["instance_id"] == invite.InstanceID && urls[name] == strings.TrimRight(invite.URL, "/") && info["connection"] == name {
				return name, nil
			}
		}
	}
	return "", errors.New("设备已配对，邀请所在的 OIS 尚未提供 Registry。请先检查 oic connections 和 oic registries")
}

func (c command) planJoin(invite *oic.HostInvitation, w workspaceChoice, path string, inputs map[string]any, progress io.Writer) (map[string]any, map[string]any, error) {
	request := map[string]any{"source": path, "inputs": inputs}
	var code map[string]any
	if d := w.catalog; d != nil {
		name, err := c.joinedRegistry(invite)
		if err != nil {
			return nil, nil, err
		}
		request["source"] = name + "/bundle/" + d.Publisher + "/workspace"
		request["version"] = "latest"
		if w.code {
			dir, err := filepath.Abs(filepath.Join(filepath.Dir(c.config), ".oic", "code-mode"))
			if err != nil {
				return nil, nil, err
			}
			code, err = servicecmd.ManageOIC(c.config, "plan_install", map[string]any{
				"source": name + "/app/" + d.Publisher + "/code-mode", "version": "latest",
				"instance": map[string]any{"name": "code-mode", "config": map[string]any{"state_dir": dir}},
			})
			if err != nil {
				return nil, nil, fmt.Errorf("Code Mode 安装预检失败，%w", err)
			}
			fmt.Fprintln(progress, "Code Mode", code["version"])
		}
	}
	plan, err := servicecmd.ManageOIC(c.config, "plan_install", request)
	if err == nil {
		fmt.Fprintln(progress, "Workspace", plan["version"])
	}
	return plan, code, err
}
