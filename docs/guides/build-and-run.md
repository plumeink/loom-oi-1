# 首版双主机 Shell 验收

> 本文只复核原有 `workbench` 验收环境，脚本含固定远端地址和服务重启。新部署请按[源码构建](../../README.md#从源码开始)与[初始化及配对](../spec/reference/cli.md)操作。

本指南在同一个 `workbench` Service 中发布四个固定命令工具。两个 Host 都加载 `shell`，Linux 工具执行 Bash，Windows 工具执行 PowerShell 7。[终端 Action 契约](../spec/reference/terminal-actions.md)

文中的 `./scripts/...`、`.local/...` 和 Go 命令从 beta 仓库根目录执行；CLI 示例按所在部署目录使用配置和 App 路径。文档位置不改变这些命令的工作目录。系统职责和实现结构见[系统架构](../spec/architecture/system.md)及[目录说明](../spec/reference/repository.md)。

## 构建和目录

要求 Go 1.25 或更新版本；本次在 Go 1.26.3 验证。Windows 运行要求 PowerShell 7 和支持 ConPTY 的系统。Linux 使用 Bash。构建命令：

```powershell
./scripts/build.ps1
```

根构建在 `dist/windows-amd64` 和 `dist/linux-amd64` 生成 OIS、OIC，并在 `dist/apps/shell-windows` 和 `dist/apps/shell-linux` 生成对应的 Shell 运行包。把目标平台的运行包整体复制到部署目录的 `apps/shell/`；清单中的入口相对包目录解析。单独构建 App 时的输出目录见 [Shell 构建说明](../../apps/shell/README.md)。

```text
deployment/
  bin/ois, oic
  ois.yaml
  oic.yaml
  tls/                       # 显式启用 HTTPS 时放置证书/私钥
  apps/shell/app.yaml
  apps/shell/runtime/oiapp-shell
  workspace/
  state/ois/config.json
  state/oic/loaded.json
```

两端部署后的清单均为 `apps/shell/app.yaml`，Windows 的 worker 文件名为 `oiapp-shell.exe`。OIC 配置中的 `app_config.shell.default_cwd` 应指向本机已存在的绝对目录。

## CLI

以下是常用操作；全部命令、参数、默认值和返回边界见 [CLI 参考](../spec/reference/cli.md)，配置来源与持久化规则见[配置参考](../spec/reference/configuration.md)。

下面的 CLI 示例从部署包根目录执行，使用已准备好的 `ois.yaml`、`oic.yaml` 和 App 包。程序名需位于 `PATH`，否则替换为可执行文件的实际路径。

```text
ois --config ois.yaml start [--foreground]
ois --config ois.yaml status
ois --config ois.yaml stop

oic --config oic.yaml start [--foreground]
oic --config oic.yaml load apps/shell/app.yaml
oic --config oic.yaml apps
oic --config oic.yaml unload shell
oic --config oic.yaml status
oic --config oic.yaml stop
```

`start` 默认后台运行；需要前台观察时加 `--foreground`。OIC 启动后用 `apps` 检查本地 ready 与中心 registered，不能只凭 `start` 成功判断工具已经可调用。

修改 OIC 启动配置后需要停止再启动。`stop` 保留 App 加载记录，`unload` 删除对应记录。旧命令句柄的生命周期止于该 worker 退出。OIS 已持久化的发布配置通过管理 API 更新，首次导入的 YAML 用于全新部署。

## 从旧终端 App 升级

首次安装直接加载所在平台的 `shell` 包。对标准示例部署，`scripts/deploy.ps1` 根据旧 App 的加载记录核对本脚本安装的清单路径，在新包就绪后更新 `workbench` 中命中旧通道、App 和 Action 的成员，保留其发布名。其他 Service 仍引用旧 App 时，脚本将其保留。

自定义安装路径或其他 Service 的旧官方绑定按下列顺序切换。

1. 列出依赖旧来源的 Service，保留配置副本。安排切换时先让旧命令结束，通过原来的 `write_stdin` 领取最后一次输出。OIC 重启或卸载旧 App 会结束该 worker 的会话，已有 `session_id` 无法在新实例续接。
2. 在每台 Host 放置对应平台的 Shell 包，将旧 `app_config.bash` 或 `app_config.powershell` 的设置复制到 `app_config.shell`，保留本机工作目录、环境、限额和解释器设置。重启 OIC，执行 `oic --config oic.yaml load apps/shell/app.yaml`。用 `oic --config oic.yaml apps` 确认 `shell` ready 且 registered。
3. 对每份受影响的 Service，用管理凭据读取 `GET /api/v1/services/{id}`。从响应取出完整的 `actions`、`events`、`access`、`publish` 构造 PUT 请求体。只把已确认属于旧官方命令 App 的成员的 `source.app` 改成 `shell`，保留该成员的 `source.channel`、`source.action`、发布名以及其余成员和访问设置。将整份定义 `PUT /api/v1/services/{id}`。沿用相同入口和工具名的消费者可继续调用。使用 `loom.expected_source` 的客户端应重新发现来源。旧 vMCP 的同名 Service 被原生 PUT 接管后，今后使用 Service 管理接口维护它。[Service API 与旧配置兼容规则](../spec/reference/service.md)
4. 在 `tools/list` 中确认 Linux 和 Windows 的解释器及别名，分别执行短命令，再用同一 Host 上的 `write_stdin` 接续长命令。所有依赖方切换后，从对应 Host 执行 `oic --config oic.yaml unload bash` 或 `oic --config oic.yaml unload powershell`，移除旧包的加载记录。

## 原 beta 环境的部署步骤

`scripts/deploy.ps1` 构建两平台产物，并部署到 `admin@121.199.175.151:/home/admin/loom-oi-beta` 和当前 beta worktree 的 `.local/windows`。重复部署会先停止本次 beta 服务并保留持久状态。它不修改 main、alpha、其他 worktree 或远端其他服务。

```powershell
./scripts/deploy.ps1
```

默认部署不要求 Token，也不生成凭据。显式 `-RequireToken` 时脚本生成或复用 `.local/credentials.json`，Linux 环境文件为 `secrets.env`（0600）。管理、vMCP 和两通道的凭据独立；App worker 和命令使用受控环境，不继承 OIS/OIC token。

默认使用 HTTP，不需要证书。显式启用 HTTPS 时可加载公共 CA 签发的证书；只有使用私有 CA 才需额外配置客户端信任。`scripts/devcert` 为显式 HTTPS 测试模式提供独立 CA，不改变系统信任、不关闭校验。证书、监听和 Token 的完整配置见[接入配置](access-configuration.md)。

本版 MCP 验收入口为 `http://121.199.175.151:25100/mcp/workbench`，默认无需认证头或 CA 文件。HTTP API 消费入口为 `POST /api/v1/exec`，请求格式见 [HTTP 执行参考](../spec/reference/ois-api.md#3-rest-执行)。下面通过 PowerShell 模块验证 MCP 连接：

```powershell
Import-Module ./scripts/McpClient.psm1
$mcp = Connect-LoomMcp -Url 'http://121.199.175.151:25100/mcp/workbench'
Invoke-LoomTool $mcp linux_exec_command @{ cmd = 'ls -l' }
Invoke-LoomTool $mcp windows_exec_command @{ cmd = 'Get-ChildItem' }
$mcp.Client.Dispose()
```

单独启动 Windows OIC：`.local/windows/bin/oic.exe --config .local/windows/oic.yaml start`。只有显式配置 `ois.credential_env` 时才需先设置相应环境变量。Linux 启用 Token 的部署在远端部署目录 `/home/admin/loom-oi-beta` 中执行 `set -a; . ./secrets.env; set +a` 导入配置环境，再从该环境启动对应服务。

## 接续长命令与终端输入

`exec_command` 返回 `session_id` 时，用同组 `write_stdin` 接续；`chars=""` 只等待并领取后续输出。十分钟任务的首次调用可设置 `yield_time_ms=1000`，再用原句柄、空输入和 `yield_time_ms=30000` 顺序轮询，直到返回 `exit_code`。不要另起 `exec_command` 代替续接；完整参数与示例见[终端 Action](../spec/reference/terminal-actions.md)。

需要后续输入时，首次调用设置 `tty=true`。输入按原样交付：Linux `read` 用 `\n` 提交，Windows ConPTY 的 `Read-Host` 用 `\r` 模拟 Enter。输出可能包含终端回显和控制序列。

PowerShell MCP 模块将工具结果中的 `_meta.call_id` 复制为返回对象的 `_call_id`，便于记录调用证据；原始 HTTP/MCP 响应格式及取消规则见 [OIS API](../spec/reference/ois-api.md)。

## 验证

```powershell
go test -count=1 -timeout=180s ./...
go vet ./...
./scripts/acceptance-commands.ps1
./scripts/acceptance-commands.ps1 -LongRunningOnly
./scripts/acceptance-failures.ps1
./scripts/acceptance-lifecycle.ps1
./scripts/acceptance-reclamation.ps1
./scripts/acceptance-access.ps1 # 验证四种访问模式，最后恢复默认匿名HTTP
```

根目录 `go test ./...` 只覆盖主模块；Shell 需在 Linux 和 Windows 上分别进入 `apps/shell` 执行 `go test -count=1 -timeout=180s ./...` 和 `go vet ./...`。Linux 对根模块和 Shell 另运行 `go test -race ./...`。Windows 原生 ConPTY 与进程回收在 Windows 上验证。

长测必须先完成，再运行会停止或重启主服务的验收。`acceptance-management.ps1` / channelprobe 保留为显式 HTTPS+Token 部署的回归工具。实际业务调用全部从本机经同一个 Service 发出；SSH 用于部署、服务生命周期和独立进程核验。原始 JSONL 证据留在 `.local/reports`，不含 token。

已执行结果保存在[beta 首版报告](../reports/beta/acceptance-report.md)、[访问模式验证](../reports/beta/access-verification.md)和[独立 App 验收](../reports/beta/app-independence.md)，报告中的部署状态按其记录时间解释。
