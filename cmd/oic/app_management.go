package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/wyw-ai/loom-oi/internal/oic"
)

func (c command) appManagement(in io.Reader, out, progress io.Writer) error {
	if len(c.args) != 2 || (c.args[1] != "enable" && c.args[1] != "disable") {
		return errors.New("app-management requires enable or disable")
	}
	enable := c.args[1] == "enable"
	flags := []string{"--connection", "--restart", "--expect-host", "--expect-instance"}
	if enable {
		flags = append(flags, "--publisher", "--workspace-root", "--delegate")
	}
	if err := c.validateFlags(flags...); err != nil {
		return err
	}
	f := c.flags
	host, profile, err := oic.AppManagementTarget(c.config, f["--connection"])
	if err != nil {
		return err
	}
	if f["--expect-host"] != "" && f["--expect-host"] != host || f["--expect-instance"] != "" && f["--expect-instance"] != profile.InstanceID {
		return errors.New("设备或 OIS 身份与预期不符，未修改授权")
	}
	var grant *oic.AppManagementGrant
	if enable {
		grant = &oic.AppManagementGrant{Publisher: f["--publisher"]}
		if grant.Publisher == "" {
			return errors.New("app-management enable requires --publisher")
		}
		if raw := f["--delegate"]; raw != "" {
			grant.Delegate = strings.Split(raw, ",")
		}
		if folder := f["--workspace-root"]; folder != "" {
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			root, err := workspaceRoot(folder, c.config, filepath.Join(filepath.Dir(c.config), ".oic"), exe)
			if err != nil {
				return err
			}
			grant.WorkspaceRoot = root
		}
		if f["--non-interactive"] == "" {
			fmt.Fprintf(progress, "设备 %s · OIS %s (%s)\n允许该站点的设备管理员查看应用，并从该站点 Registry 安装、运行 %s 的程序（使用本机账户权限）。\n可启停、升级和卸载由此管理员安装的应用。\n", host, profile.URL, profile.InstanceID, grant.Publisher)
			if len(grant.Delegate) > 0 {
				fmt.Fprintln(progress, "额外委托本机已安装的同源包及其实例：", strings.Join(grant.Delegate, ", "))
			}
			if grant.WorkspaceRoot != "" {
				fmt.Fprintln(progress, "允许用以下目录安装只读工作区：", grant.WorkspaceRoot)
			}
			if f["--restart"] != "" {
				fmt.Fprintln(progress, "将使用当前程序重启 OIC 并保留原登录启动设置。")
			}
			fmt.Fprint(progress, "确认以上范围并替换此连接的应用管理授权吗？ [y/N] ")
			scan := bufio.NewScanner(in)
			if !scan.Scan() {
				return errors.New("未确认授权")
			}
			switch strings.ToLower(strings.TrimSpace(scan.Text())) {
			case "y", "yes", "是":
			default:
				return errors.New("已取消授权")
			}
		}
	}
	if err = c.applyAppGrant(host, profile, grant, f["--restart"] != ""); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(map[string]any{"host": host, "connection": profile.Name, "app_management": enable, "restarted": f["--restart"] != ""})
}

func (c command) applyAppGrant(host string, profile oic.ConnectionConfig, grant *oic.AppManagementGrant, restart bool) error {
	if err := oic.SetAppManagement(c.config, host, profile, grant); err != nil {
		return err
	}
	if restart {
		if c.running() {
			if err := c.svc([]string{"stop"}, io.Discard); err != nil {
				return fmt.Errorf("已写入设置，停止旧进程失败，请手动重启 OIC：%w", err)
			}
		}
		if err := c.svc([]string{"start"}, io.Discard); err != nil {
			return fmt.Errorf("已写入设置，启动 OIC 失败：%w", err)
		}
		hook := command{config: c.config, args: []string{"autostart", "enable"}}
		if err := hook.setLoginHook(io.Discard, true); err != nil {
			return fmt.Errorf("已重启 OIC，登录启动入口更新失败：%w", err)
		}
		return nil
	}
	if !c.running() {
		return nil
	}
	if err := c.manage("reload_connections", nil, io.Discard); err != nil {
		return fmt.Errorf("已写入设置，当前进程尚未应用变更，请重启 OIC：%w", err)
	}
	return nil
}
