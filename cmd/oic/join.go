package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wyw-ai/loom-oi/internal/oic"
	"github.com/wyw-ai/loom-oi/internal/servicecmd"
)

type workspaceChoice struct {
	root, name       string
	apps             []string
	write, autostart bool
	catalog          *registryJoin
	code, manage     bool
}

// Check the real directory, including junctions on Windows. Do not expose
// OIC's state, credentials or executables through the project itself.
func workspaceRoot(path string, privatePaths ...string) (string, error) {
	if len(path) >= 2 && (path[0] == '"' || path[0] == '\'') && path[0] == path[len(path)-1] {
		path = path[1 : len(path)-1]
	}
	if !filepath.IsAbs(path) {
		return "", errors.New("请填写工作区的绝对路径")
	}
	root, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return "", errors.New("请选择已有的文件夹")
	}
	for _, other := range privatePaths {
		abs, err := filepath.Abs(other)
		if err != nil {
			return "", err
		}
		// The configuration and state directory may not exist until pairing.
		part := abs
		for {
			real, err := filepath.EvalSymlinks(part)
			if err == nil {
				suffix, err := filepath.Rel(part, abs)
				if err != nil {
					return "", err
				}
				abs = filepath.Join(real, suffix)
				break
			}
			if !os.IsNotExist(err) || part == filepath.Dir(part) {
				return "", err
			}
			part = filepath.Dir(part)
		}
		if rel, err := filepath.Rel(root, abs); err == nil && filepath.IsLocal(rel) {
			return "", errors.New("工作区不能包含 OIC 的程序、配置、状态或邀请文件")
		}
		if rel, err := filepath.Rel(abs, root); err == nil && filepath.IsLocal(rel) {
			return "", errors.New("工作区不能位于 OIC 状态或安装目录内")
		}
	}
	return root, nil
}

func askDirectory(ask func(string) (string, error), pick func() (string, error)) (string, error) {
	prompt := "工作区目录（已有文件夹的绝对路径） "
	if pick != nil {
		prompt = "工作区目录（输入绝对路径，或按回车选择文件夹） "
	}
	path, err := ask(prompt)
	if err != nil || path != "" || pick == nil {
		return path, err
	}
	path, err = pick()
	if err == nil && path == "" {
		return "", errors.New("已取消选择，未接入设备")
	}
	return path, err
}

func (c command) promptWorkspace(in io.Reader, progress io.Writer, invite *oic.HostInvitation) (workspaceChoice, error) {
	var w workspaceChoice
	catalog, err := readJoinSource(c.flags["--bundle"])
	if err != nil {
		return w, err
	}
	w.catalog = catalog
	scan := bufio.NewScanner(in)
	ask := func(prompt string) (string, error) {
		if _, err := fmt.Fprint(progress, prompt); err != nil {
			return "", err
		}
		if !scan.Scan() {
			if err := scan.Err(); err != nil {
				return "", err
			}
			return "", errors.New("输入已结束，未确认接入")
		}
		line := strings.TrimSpace(strings.TrimPrefix(scan.Text(), "\uFEFF"))
		if !utf8.ValidString(line) || strings.IndexFunc(line, unicode.IsControl) != -1 {
			return "", errors.New("输入包含无效字符，请使用 UTF-8")
		}
		return line, nil
	}
	yes := func(prompt string) (bool, error) {
		line, err := ask(prompt + " [y/N] ")
		if err != nil {
			return false, err
		}
		switch strings.ToLower(line) {
		case "y", "yes", "是":
			return true, nil
		case "", "n", "no", "否":
			return false, nil
		}
		return false, errors.New("请输入 y 或 n，回车默认拒绝")
	}

	fmt.Fprintf(progress, "接入 OIS %s\n设备 ID %s\n", invite.URL, invite.HostID)
	path, err := askDirectory(ask, consoleFolderPicker(in))
	if err != nil {
		return w, err
	}
	exe, err := os.Executable()
	if err != nil {
		return w, err
	}
	w.root, err = workspaceRoot(path, c.config, filepath.Join(filepath.Dir(c.config), ".oic"), c.flags["--invite"], filepath.Dir(c.flags["--bundle"]), exe)
	if err != nil {
		return w, err
	}
	host, _ := os.Hostname()
	w.name, err = ask(fmt.Sprintf("设备和工作区名称 [%s] ", host))
	if err != nil {
		return w, err
	}
	if w.name == "" {
		w.name = host
	}
	if w.name == "" || len(w.name) > 256 {
		return w, errors.New("名称不能为空，最长 256 个 UTF-8 字节")
	}

	w.apps = []string{"filesystem"}
	fmt.Fprintln(progress, "接入后，获授权的调用方可以列出和读取该目录中的文件，包括隐藏文件。")
	w.write, err = yes("允许新建和修改工作区文件吗？")
	if err != nil {
		return w, err
	}
	fmt.Fprintln(progress, "警告：Shell 可用当前系统账户执行命令，能读写工作区以外的文件，文件只读设置无法限制 Shell。")
	shellPrompt := "允许 Shell 执行命令吗？"
	if runtime.GOOS == "windows" {
		shellPrompt = "允许 Shell 执行命令吗？（需要 PowerShell 7 / pwsh）"
	}
	shell, err := yes(shellPrompt)
	if err != nil {
		return w, err
	}
	if shell {
		if runtime.GOOS == "windows" {
			if _, err := exec.LookPath("pwsh"); err != nil {
				return w, errors.New("使用 Shell 需要 PowerShell 7 (pwsh)，请先安装或关闭 Shell")
			}
		}
		w.apps = append(w.apps, "shell")
	}
	skills, err := yes("启用 Skills，列出和读取工作区 .agents/skills 和 .codex/skills 中的技能吗？")
	if err != nil {
		return w, err
	}
	if skills {
		w.apps = append(w.apps, "skills")
	}
	if catalog != nil {
		fmt.Fprintf(progress, "将从本次邀请的 Registry 安装 %s 发布的最新工作区。\n", catalog.Publisher)
		if catalog.CodeMode {
			w.code, err = yes("同时安装并启动本机 Code Mode 吗？允许在本机运行 Lua 程序，不授予远程管理权限。")
			if err != nil {
				return w, err
			}
		}
		w.manage, err = yes(fmt.Sprintf("允许这台 OIS 的设备管理员从 %s 安装并运行应用，管理新安装的应用和本次选中的工作区、Code Mode（含升级、启停与卸载）吗？程序可使用本机账户权限。", catalog.Publisher))
		if err != nil {
			return w, err
		}
	}
	w.autostart, err = yes("登录系统时自动启动 OIC 吗？")
	if err != nil {
		return w, err
	}
	access := "只读"
	if w.write {
		access = "读写"
	}
	onOff := func(enabled bool) string {
		if enabled {
			return "开启"
		}
		return "关闭"
	}
	fmt.Fprintf(progress, "\n%s → %s\n工作区 %s\n文件 %s · Shell %s · Skills %s · 登录自启 %s\n", w.name, invite.URL, w.root, access, onOff(shell), onOff(skills), onOff(w.autostart))
	if w.catalog != nil && w.catalog.CodeMode {
		fmt.Fprintln(progress, "Code Mode", onOff(w.code))
	}
	if catalog != nil {
		fmt.Fprintln(progress, "远程应用管理", onOff(w.manage))
	}
	confirmed, err := yes("确认以上范围并立即接入吗？")
	if err != nil {
		return w, err
	}
	if !confirmed {
		return w, errors.New("已取消接入")
	}
	return w, nil
}

func (c command) join(in io.Reader, out, progress io.Writer) error {
	if err := c.validateFlags("--invite", "--bundle", "--ca-file"); err != nil {
		return err
	}
	f := c.flags
	if len(c.args) != 1 || f["--invite"] == "" || f["--bundle"] == "" || f["--non-interactive"] != "" {
		return errors.New("join requires --invite <file> --bundle <workspace-bundle/bundle.yaml> and local confirmation")
	}
	invite, err := oic.ReadInvitation(f["--invite"])
	if err != nil {
		return err
	}
	bundle, err := filepath.Abs(f["--bundle"])
	if err != nil {
		return err
	}
	if info, err := os.Lstat(bundle); err != nil || !info.Mode().IsRegular() || filepath.Base(bundle) != "bundle.yaml" {
		return errors.New("请选择本机的 Workspace Bundle 文件 bundle.yaml")
	}
	w, err := c.promptWorkspace(in, progress, invite)
	if err != nil {
		return err
	}
	fmt.Fprintln(progress, "正在连接 OIS…")
	changed, err := invite.Join(context.Background(), c.config, w.name, f["--ca-file"])
	if err != nil {
		return err
	}
	if err = c.activateConnection(changed, io.Discard); err != nil {
		return err
	}
	fmt.Fprintln(progress, "正在启动工作区…")
	inputs := map[string]any{
		"root": w.root, "name": w.name, "apps": strings.Join(w.apps, ","),
		"read_only": !w.write, "require_all_apps": true,
	}
	plan, code, err := c.planJoin(invite, w, bundle, inputs, progress)
	if err != nil {
		return err
	}
	if plan["bundle"] != "workspace" {
		return errors.New("join requires the Workspace Bundle")
	}
	if _, err := servicecmd.ManageOIC(c.config, "install_app", map[string]any{"plan_id": plan["plan_id"]}); err != nil {
		return err
	}
	id, err := c.joinedWorkspace(w)
	if err != nil {
		return err
	}
	if w.autostart || plan["installed"] == true {
		mode := "disable"
		if w.autostart {
			mode = "enable"
		}
		hook := command{config: c.config, args: []string{"autostart", mode}}
		if err := hook.loginHook(io.Discard); err != nil {
			return fmt.Errorf("工作区已上线，设置登录自启失败：%w", err)
		}
	}
	if code != nil {
		if _, err = servicecmd.ManageOIC(c.config, "install_app", map[string]any{"plan_id": code["plan_id"]}); err != nil {
			return fmt.Errorf("工作区已上线，Code Mode 未能启动，%w", err)
		}
		fmt.Fprintln(progress, "Code Mode 已启动。")
	}
	if w.manage {
		delegated := []string{"bundle:workspace"}
		if w.code {
			delegated = append(delegated, "code-mode")
		}
		host, profile, e := oic.AppManagementTarget(c.config, "default")
		if e != nil || host != invite.HostID || profile.InstanceID != invite.InstanceID {
			return errors.New("设备身份已变化，未开启远程管理")
		}
		if e = c.applyAppGrant(host, profile, &oic.AppManagementGrant{Publisher: w.catalog.Publisher, Delegate: delegated}, false); e != nil {
			return fmt.Errorf("工作区已上线，但未能开启远程管理：%w", e)
		}
	}
	fmt.Fprintf(progress, "工作区 %s 已上线。\n", w.name)
	return json.NewEncoder(out).Encode(map[string]any{"host_id": invite.HostID, "workspace_id": id, "name": w.name, "apps": w.apps, "read_only": !w.write, "autostart": w.autostart, "app_management": w.manage})
}

// The manager's "ready" precedes initialization of its children. Wait for
// both the local project and the publication acknowledgement from this OIS.
func (c command) joinedWorkspace(w workspaceChoice) (string, error) {
	response, err := servicecmd.ManageOIC(c.config, "test", map[string]any{"ref": "workspace-manager.list_workspaces", "arguments": map[string]any{}})
	if err != nil {
		return "", err
	}
	result, _ := response["result"].(map[string]any)
	if message, _ := result["initialization_error"].(string); message != "" {
		return "", fmt.Errorf("工作区初始化失败：%s", message)
	}
	rows, _ := result["workspaces"].([]any)
	if len(rows) != 1 {
		return "", errors.New("未找到唯一的初始工作区，请检查 OIC 配置")
	}
	view, _ := rows[0].(map[string]any)
	id, _ := view["workspace_id"].(string)
	apps, _ := view["apps"].([]any)
	if id == "" || view["name"] != w.name || view["directory"] != "" || !slices.EqualFunc(w.apps, apps, func(a string, b any) bool { return a == b }) {
		return "", errors.New("已存在的工作区与选择不符")
	}
	if view["status"] != "ready" {
		return "", fmt.Errorf("工作区未就绪：%v（%v）", view["status"], view["error"])
	}
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		links, err := servicecmd.ManageOIC(c.config, "connections", nil)
		if err != nil {
			return "", err
		}
		connections, _ := links["connections"].([]any)
		if len(connections) != 1 {
			return "", errors.New("join requires one OIS connection")
		}
		link, _ := connections[0].(map[string]any)
		published, _ := link["published"].([]any)
		if link["registered"] == true && slices.Contains(published, any("workspace-manager-"+id)) {
			return id, nil
		}
	}
	return "", errors.New("本机工作区已创建，OIS 尚未确认发布，请检查连接和 workspace-manager 发布授权")
}
