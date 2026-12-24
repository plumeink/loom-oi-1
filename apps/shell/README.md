# Shell OIApp

`shell` 在 Linux 和 macOS 上运行 Bash，在 Windows 上运行 PowerShell 7。各平台提供相同的 `exec_command` 和 `write_stdin`。每个 [工作区](../workspace/README.md) 独立启动 worker，两个 Action 在实例内共享进程、终端、会话和输出缓冲。工作区调用的初始 `workdir` 须位于该项目内，命令执行时仍继承系统账户或容器权限。

## 构建与加载

本目录为独立的 Go 模块，使用 Go 1.25+ 构建。对应解释器须安装在目标 Host 上。在本目录执行以下命令，复制整个目标包到 Host，并用 OIC 加载其中的 `app.yaml`。

| 平台 | 构建命令 | 生成的清单 |
| --- | --- | --- |
| Linux | `sh ./build.sh` | `dist/shell-linux/app.yaml` |
| macOS | `go run ./cmd/package -os darwin -arch arm64 -out ./dist/shell-darwin` | `dist/shell-darwin/app.yaml` |
| Windows | `./build.ps1` | `dist/shell-windows/app.yaml` |

交叉构建可直接指定目标，例如 `go run ./cmd/package -os linux -arch amd64 -out ./dist/shell-linux`。打包命令将 worker 放入 `runtime/`，从 `app.yaml.tmpl` 生成平台清单。在 Linux 和 Windows 各运行 `go test ./...` 可验证本机的命令、交互终端、取消及进程回收行为。部署 Linux worker 时须保留可执行权限。

```sh
oic --config /opt/oi/oic.yaml load /opt/oi/apps/shell/app.yaml
oic --config /opt/oi/oic.yaml apps
```

## Action 与会话

| Action | 参数 | 执行结果 |
| --- | --- | --- |
| `exec_command` | 必填 `cmd`，可选 `workdir`、`tty`、`yield_time_ms`、`max_output_tokens` | 新建一次执行，已退出时返回 `output` 和 `exit_code`，仍在运行时返回 `output` 和 `session_id`。 |
| `write_stdin` | 必填 `session_id`，可选 `chars`、`yield_time_ms`、`max_output_tokens` | 空 `chars` 领取后续输出。非空 `chars` 写入以 `tty: true` 启动的会话，再领取输出。 |

每次新执行启动独立解释器。Linux 使用 `bash --noprofile --norc -c`，Windows 使用 `pwsh -NoLogo -NoProfile -Command`，管道模式下附加 `-NonInteractive`。默认管道模式从启动起读取标准输入即得到 EOF。交互模式使用 Linux PTY 或 Windows ConPTY，输入原样发送。通常以 `\n` 提交 Bash 输入，以 `\r` 提交 PowerShell 的 `Read-Host`。

会话限于创建它的 worker、Service 和可信访问身份，同时只允许一次读写，冲突返回 `SESSION_BUSY`。两个 Action 使用清单中同一根 runtime。`exec_command` 默认等待 10000 毫秒。继续读取默认等待 5000 毫秒，写入默认等待 250 毫秒，允许范围为 0–30000 毫秒。未退出的命令可以通过 `session_id` 继续读取。达到输出预算时按头尾展示，结果标记 `output_truncated` 和 `omitted_bytes`，每批输出只交付一次。

长命令只启动一次。想等一分钟时，先用 `yield_time_ms=30000`。若收到 `session_id`，在同一工作区调用 `write_stdin`，传入原 `session_id`、`chars=""` 和 `yield_time_ms=30000`。输出为空也按返回字段判断，仍有 `session_id` 时可以继续等待，收到 `exit_code` 时结束。直接传 `60000` 会在启动或写入前返回 `INVALID_ARGUMENT`，请修正参数。若传输中断导致结果未知，先核对执行状态，避免重复启动命令。

`cancel` 按 `call_id` 定位。取消尚未交付结果的新执行会回收其进程，取消 `write_stdin` 结束该次读写等待。worker 关闭时回收会话和普通后代进程，重启或重新加载后需要重新创建会话。

## Host 配置

```yaml
app_config:
  shell:
    default_cwd: /opt/workspace
    shell_path: /usr/bin/bash
    env: {LANG: C.UTF-8}
    limits:
      max_concurrent_sessions: 8
      session_buffer_bytes: 1048576
      max_cmd_bytes: 65536
      max_input_bytes: 65536
      max_output_tokens: 20000
      max_runtime_ms: 1800000
      idle_timeout_ms: 600000
      finished_session_ttl_ms: 600000
      max_finished_sessions: 32
    terminal: {columns: 120, rows: 40}
```

`shell_kind` 可省略，也可显式设为目标平台的 `bash` 或 `powershell`。`shell_path` 默认在 PATH 查找 `bash` 或 `pwsh`。在 Windows 上可将 `default_cwd` 设为已有的 `C:\work`，`shell_path` 设为 `C:\Program Files\PowerShell\7\pwsh.exe`。省略 `default_cwd` 时使用 worker 工作目录，相对的执行参数 `workdir` 基于 `default_cwd` 解析。进程以 worker 的系统权限运行。`env` 中的条目覆盖允许继承的环境变量。

示例中的限制和终端尺寸为默认值。各项限额须为正数，输出缓冲范围为 4–67108864 字节，输出预算上限为 40000，行列各为 1–32767。闲置超时由会话操作续期。协议使用 UTF-8 JSON Lines，首帧为 `start`。会话范围来自可信的 `context.access_identity` 和 `context.instance_ref`。

从旧 App 迁移时，将原 Host 配置 `app_config.bash` 或 `app_config.powershell` 下的字段移到 `app_config.shell`。完成旧会话后卸载旧 App，重启 OIC 并加载新包。将 Service 成员的 `source.app` 改为 `shell`，原有工具发布名和 Action 名可以继续使用。
