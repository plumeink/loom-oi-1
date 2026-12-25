# CLI 与进程生命周期

[本机进程和开发加载](#current) · [首次接入](#target) · [OIC 的设备、应用和消费命令](#oic-cli) · [OIS 管理](#ois-cli) · [脚本约定](#cli-options)。使用各自二进制的 `help --json` 核对命令。

配置字段见[配置参考](configuration.md)，App 定义与 worker 协议见 [App runtime](app-runtime.md)，命令执行参数见[终端 Actions](terminal-actions.md)。

<a id="current"></a>

<a id="device-join"></a>
## 交互式设备接入

`oic --config <配置路径> join --invite <临时邀请文件> --bundle <工作区 Bundle 清单>` 将本机确认、配对、安装、可选登录自启串联。目录、名称、写入、终端、Skills 和登录自启均由设备本人决定。文件读取为基础能力。终端拥有运行账户的系统权限，工作目录不能作为沙箱。保留 `connect` 和 `install` 作为独立操作，独立 OI 无需接入消费产品。

<a id="app-management"></a>
### 在本机允许或撤销应用管理

使用 Registry 引导包接入时，`join` 另行询问是否允许该站点管理应用，默认关闭。明确同意会委托本次的 `bundle:workspace` 和选装的 `code-mode`，允许管理员从同一站点安装授权发布者的程序。程序以设备上的当前账户权限运行。仅选择 Code Mode 不开放远程管理。

已配对设备不需要再次兑换邀请。下例选择已有的同源包。每次启用均以完整名单替换此前的委托，省略 `--delegate` 时不接管既有本机包。

```sh
oic --config oic.yaml app-management enable --connection default --publisher polaris-b --delegate bundle:workspace,code-mode --restart
oic --config oic.yaml app-management disable --connection default --restart
```

- 用 `--expect-host` 和 `--expect-instance` 指定预期的设备和 OIS 身份，不一致时拒绝修改。连接须使用 HTTPS/WSS、已配对的设备凭据且无其他管理授权。
- 可选 `--workspace-root <绝对目录>` 仅批准从 Registry 新装只读工作区 Bundle 使用这个目录。目录须在本机确认，不授权 Shell、写入和其他子应用。
- `--restart` 使用当前程序重启 OIC 并保留登录启动设置。使用同版本运行中的 OIC 可省略该参数以重载连接。撤销授权保留本机的应用和数据，重新打开管理页面核对结果。

## 命令与参数

从空目录启动 `ois start` 会为缺失的默认文件 `ois.yaml` 执行[初始化](../../../internal/ois/bootstrap.go)。新配置监听 `127.0.0.1:25100`，生成本机管理员凭据并启用本地 Core。也可用 `ois init` 预先创建并检查配置。手写文件省略监听地址时仍采用 `:25100`。首次使用 `oic start` 可以只初始化本机，接入已有 OIS 用 `oic connect`。设备配对与[消费授权](ois-api.md)分别管理。

```text
ois [--config <path>] init
ois [--config <path>] start [--foreground]
ois [--config <path>] status | stop | restart
oic [--config <path>] start [--foreground]
oic [--config <path>] status | stop | restart
oic [--config <path>] load <app.yaml>
oic [--config <path>] apps
oic [--config <path>] unload <app-code>
```

省略 `--config` 使用当前目录的 `ois.yaml` 或 `oic.yaml`，Windows 可执行文件带 `.exe`。`--foreground` 适合容器或外部服务管理器。更多命令与适用参数见下文的 [OIC](#oic-cli) 和 [OIS](#ois-cli) 表格。

## start、status 与 stop

`start` 默认派生后台进程，将 stdout、stderr 追加到 `state_dir/ois.log` 或 `state_dir/oic.log`。Linux 使用独立 session，Windows 使用隐藏的独立进程。当前实现不安装 systemd 或 Windows Service；需要外部服务管理器时使用 `start --foreground`。

后台启动使用 15 秒的就绪轮询窗口，收到本地控制端的状态响应后打印 JSON 并结束 CLI。这个成功结果表示服务进程和本地控制接口已就绪；OIC 此时可能还在恢复 App、连接 OIS 或等待登记确认。应继续检查 `status` 和 `apps`，分别确认通道已连接和所需 Action 已就绪。启动未就绪会提示检查日志。单次本地控制请求的客户端超时为 20 秒，因此轮询窗口不是整个 CLI 操作的严格耗时上限；请求超时也不能作为后台操作已回滚的证明，应重新查询状态。

同一配置已有可访问实例时，再次 `start` 返回该实例的状态。每个 `state_dir` 使用操作系统文件锁避免重复启动，不应让两个服务实例共用同一个状态目录。

在线时，`status` 返回本机进程及相应服务的状态。以下为 OIC 示例。

```json
{"running":true,"pid":12345,"service":"oic","status":{"running":true,"connected":true,"host_id":"linux-151","channel_id":"linux-151","app_count":1}}
```

| 服务 | `status` 中的内容 |
|---|---|
| OIS | `running`、主 `listen`、`channels.configured/online`、`apps.registered/available`、`tools.configured/available`、`vmcps` 与 `services` 数量。登记计数可包含已离线通道的最后快照。可用计数要求在线且完成登记。 |
| OIC | `running`、`connected`、`host_id`、`channel_id`、`app_count`，以及存在错误时的 `last_error`。`connected` 表示通道已绑定；App 登记状态另看 `apps`。 |

找不到有效本地服务记录时，`status` 返回 `{"running":false}`。已有记录但控制请求失败时，只有确认 PID 已退出才返回该结果，否则报错。本机进程控制以配置对应的状态目录定位实例。

`stop` 请求资源清理，然后等待服务进程退出，正常输出 `{"stopped":true}`。停止未运行的服务会报错。前台服务也可以通过 Ctrl+C 停止；Linux 还处理 SIGTERM。日常停止使用 CLI，不需要手工处理 PID 或本地控制凭据。

- 停止 OIS 会关闭 HTTP/HTTPS 监听和 OIC 通道，已接受而未返回的调用可能以 `CALL_RESULT_UNKNOWN` 结束。它不等同于停止远端 OIC 或终端 App 中的执行。
- 停止 OIC 会取消宿主调用、关闭 worker 并回收其托管进程；保留 App 加载记录。再次启动重载 App，但旧命令 `session_id` 不恢复。
- OIC 通道断开后会重连并重新登记；worker 崩溃后不会自动重启。

## 安装与本机开发加载的区别

新部署用 [`install` 和 `run`](#oic-cli) 管理包与实例，`packages` 调用内置管理的 `list_apps`。直接加载开发目录用下文的 `load`。旧 `workspace_manager` 配置仍有 [LegacyWorkspacePackage](../../../cmd/oic/commands.go) 分支，无额外选项安装旧清单可能仅记录原路径。新工作区统一按 [Bundle](packages.md#bundle) 安装，不依赖此分支。

## OIC 的 load、apps、unload

`oic load <app.yaml>` 将 App YAML 的路径按调用 CLI 时的当前目录解析为绝对路径，发送给已运行的本机 OIC。OIC 直接读取本机文件。普通 App 可独立加载，不要求先执行 `install`。启用工作区管理时，`workspace` 及 `wi_` 前缀留给管理 App 和受管实例，不能手动加载或卸载。

加载过程解析 Action Schema 和有效 runtime，依次启动所需 worker 并检查 `ready`/handler；每个 worker 的 ready 等待期限为 10 秒。所有入口就绪后才保存加载记录并发布登记；中途失败会回滚本次启动的 worker。

同一 `app.code` 的已加载定义、App 目录和本机 App 配置相同时，重复 `load` 幂等，不重新启动 worker；仅 YAML 空白变化不算定义变化。已加载 App 的定义发生变化会返回 `APP_ALREADY_LOADED`，需要先 `unload` 再 `load`。已经退出的 worker 不会因为同定义重复 `load` 自动恢复，也应先卸载再加载。

`load` 返回该 App 状态，`apps` 返回按 `app` 排序的状态数组，包含已加载的普通 App 和受管实例。

| 字段 | 含义 |
|---|---|
| `app`、`path` | 普通 App 的代码与本机清单绝对路径。受管实例的 `app` 为实例 ID，内置工作区管理入口的路径为 `builtin:workspace`。 |
| `package`、`workspace_id` | 受管实例对应的包代码和所属工作区标识，缺省字段省略。 |
| `ready` | 本机 App 的全部所需 worker 是否可用。 |
| `registered`、`registration` | OIS 是否确认相应登记；文本为 `pending` 或 `registered`。登记完成仍可能报告某个 Action 不可用，必须同时看 `ready`。 |
| `actions` | 各 Action 的 `name`、`description`、`input_schema`、`ready`。 |
| `runtime_count` | 该 App 管理的 runtime 实例数。 |
| `error` | 有错误时返回本机加载或 worker 不可用原因。 |

OIS 暂不可达时也可以在本机加载 App，登记保持待完成状态。登记成功后还须核对 Service 发布、调用授权和成员可用性。

`oic unload <app-code>` 先删除该 App 的持久加载记录并撤销当前登记，再关闭其 worker。已有执行句柄失效；关闭阶段若报错，不会恢复已删除的记录或登记。对未加载且没有记录的 App 卸载会报 `NOT_FOUND`。

直接用 `load` 加载的 App 在 OIC 重启时重新读取保存路径上的 App YAML 和启动配置中的 `app_config`，这条开发路径不保存包副本。恢复失败的 App 保留记录并显示为不可用，不阻止其他 App 恢复；保存记录中的 App code 不能悄悄变更。修改 OIC YAML 中的本机配置需要重启 OIC，单独 `load` 不会重新读取 OIC 配置。

## 状态文件与本地控制

`state_dir` 相对配置文件目录解析，默认分别为 `.ois` 和 `.oic`。

| 文件 | 用途与保留规则 |
|---|---|
| `control.json` | 本机随机 `127.0.0.1` 控制地址、自动生成的 Bearer token、PID 和配置路径；正常退出时移除。CLI 自动使用，不是 Agent 的 MCP Token。 |
| `service.pid` | 当前服务 PID；正常退出时移除。 |
| `service.lock` | 实例锁的稳定文件；文件可在退出后保留，锁由操作系统释放。 |
| `ois.log` / `oic.log` | 后台运行日志，追加保留。前台模式直接使用其 stdout/stderr。 |
| OIC `loaded.json` | `apps` 保存普通 App 的加载记录，`packages` 保存本机安装的工作区包路径。`stop` 保留两者。`unload` 与 `uninstall` 各自清除相应条目。 |
| OIC `logs/worker-*.log` | worker stderr 诊断，单个日志保留上限约 1 MiB。 |

OIS 的业务持久配置另由 `server.data_file` 指定，不必位于 `state_dir`。这些运行文件不是供用户编辑的公开管理 API；资源变更使用[OIS API](ois-api.md)，本机生命周期使用这里的 CLI。

## 独立 App worker

`oiapp-shell`（Linux）与 `oiapp-shell.exe`（Windows）是 Shell App 对应平台的 worker，由 OIC 托管。worker 从 stdin/stdout 收发 JSONL，启动配置来自 `start.config`，诊断写入 stderr。协议结束或 stdin EOF 后退出，协议服务失败时退出码为 `1`。

两个平台包的 `app.code` 均为 `shell`。OIC 按本机清单的 `runtime.command` 启动对应二进制。命令解释器、工作目录和限额配置在 `app_config.shell` 中。[App runtime](app-runtime.md) · [终端 Actions](terminal-actions.md)

## 当前实现依据

[OIS 命令与资源](../../../cmd/ois/commands.go) · [OIC 管理和安装](../../../cmd/oic/commands.go) · [服务消费](../../../cmd/oic/consumer.go) · [设备 CLI 集成用例](../../../internal/integration/device_cli_test.go) · [CLI 生命周期](../../../internal/servicecmd/service.go) · [OIS 入口](../../../cmd/ois/main.go) · [OIC 入口](../../../cmd/oic/main.go) · [Shell worker](../../../apps/shell/cmd/worker) · [OIC 本地 App 管理](../../../internal/oic/host.go) · [工作区包操作](../../../internal/oic/packages.go) · [工作区包核验](../../../internal/oic/managed.go) · [安装、恢复与移除测试](../../../internal/oic/managed_test.go)

<a id="target"></a>

## 新装与管理

**命令状态。** 本页按当前二进制说明安装与调用。切换到[实例自动发布](service.md#instance-publication)后移除 Service 和 vMCP 相关配置、管理命令与调用参数。由实例登记触发发布，远程操作在获准目录中选择成员。下列命令行中引用 Service 的部分不进入目标协议。

**OIC 管本机，也作为获准客户端使用 OIS。OIS 管接入关系、对外发布、授权和投递。** CLI 无需直接改数据库、写 Redis 或进入其他 Pod 的目录。

### 第一次接入

[手动引导脚本和自动 Compose](../architecture/system.md#deployment)使用发行目录内的二进制和各自的持久目录。脚本允许交互确认，Compose 初始化任务等依赖就绪后按预授权非交互执行，缺少授权时列出待办。初始化任务只负责本次部署的受管环境，另一台机器通过自己的 OIC 接入。已有部署复用身份和安装记录，同一次初始化只执行一次。

以下为单机默认端口示例。接入已有 OIS 时跳过 `ois start`，改用实际服务地址。无需先安装工作区或配置 Registry。

```text
ois start
oic connect http://127.0.0.1:25100
oic packages
oic apps
oic services
```

1. `ois start` 负责首次初始化。`oic connect` 在首次配对获准后按需启动本机 OIC，已有进程则复用。只做本机管理时也可单独执行 `oic start`。独立 OIC 内置 `oic` 管理逻辑。没有允许的管理 Action 时，不会把管理 App 登记给远端。本机安装与设备接入均可在未配置 Registry 时完成。
2. `oic connect` 只需 OIS 地址。OIC 发现并核对逻辑 OIS 身份，打开授权页面，展示设备信息和核对码。管理员确认设备与允许范围后，OIS 创建或复用该设备的 Host、Channel 绑定，OIC 保存本机连接和受限凭据，沿 WS/WSS 建连、重连并登记。跨机器使用已配置的 HTTPS 地址与 WSS。授权页面或一次性邀请也可在另一台有浏览器的机器上操作。
3. **分别核准设备登记、发布、远程管理和消费范围。** 配对时可同时确认管理主体与成员范围。已获预授权或确认后，OIC 自动申请该机私有管理 Service，OIS 据实核验、发布并授权。只允许设备上线时，`oic apps` 可见本机实例，`oic services` 仍可能为空，也不开放远程安装。管理范围可稍后补授。
接入后即可进行[无 Registry 安装 Browser 并在当前 Run 使用](packages.md#browser)的验证。

### 可选示例 · 安装工作区

```powershell
oic install ./workspace-bundle/bundle.yaml --set root=F:/Loom --set name=canfuu-windows
```

上例安装的 [Bundle](packages.md#bundle) 准备四个包并初始化工作区管理实例。由该实例管理默认工作区、启动选定的应用实例并申请发布。安装前可加 `--dry-run` 核对包、实例、目录设置和操作范围。安装后分别核对本机实例、OIS 登记和托管 Service。普通包只安装时不会自动运行。无需手工创建工作区 Service 或为每个实例选择 OIS 进程。[在 RA 新建 Session 验证工作区](../goals/packages.md#windows-workspace)

<a id="oic-cli"></a>

## OIC 命令

### 本机进程和连接

| 命令 | 用途 |
| --- | --- |
| `oic start [--foreground]`、`oic stop`、`oic restart` | 启停本机宿主，按保存的期望状态恢复连接与实例。进程重启不自动补做结果未明的调用。 |
| `oic status`、`oic logs`、`oic doctor` | 查看本机服务状态、日志和诊断。分别列出连接、认证、登记、实例就绪和发布可见性，不以端口连通代替调用就绪。 |
| `oic connect <url>`、`oic connect --invite <secret-file>`、`oic connections` | 发起配对，列出持久连接名、已核实的 OIS 身份、通道、当前连接与授权状态。同一地址的身份变化时要求重新核实。 |
| `oic disconnect <connection>`、`oic forget <connection>` | 前者断开并暂停自动重连，保留配置以便再次连接。后者移除本地连接记录与对应凭据。服务端授权的撤销单独核对。 |
| `oic autostart enable`、`oic autostart disable` | 在支持的平台配置或取消登录自启。禁用后保留安装和连接记录。 |
| `oic version`、`oic help` | 查看程序版本、协议能力和命令用法。 |

### 包、分发与实例

安装来源、Bundle 计划、可选 Registry、版本选择和管理 Action 以[安装契约](packages.md)为准。本机 CLI 与内置 `oic` 管理 App 共用宿主实现及状态记录。远程调用者使用获授的管理 Service，不能直接操作本地控制接口。每次操作都要核对实际目标 Host、可用来源及管理范围。

已连接的 OIS 启用[设备只读 Registry](packages.md#device-registry)后，`oic connections` 中该连接的 `registered` 变为 `true` 时即可查包。无需另填源地址或读取凭据。例如连接名为 `office` 时，可执行以下命令。

```powershell
oic registries
oic search workspace --packages --registry office
oic install office/bundle/official/workspace --version latest --dry-run --set root=F:/Loom --set name=project
```

`registries` 列出可用的名称与地址，`automatic` 列出自动源的连接、OIS 实例和 Service。已有手工源或默认选择不会被覆盖。无手工源且仅有一个自动源时，可以省略搜索的 `--registry` 并用短名安装。移除手工源用 `registry remove`，自动源随连接断开和重连。

Registry 安装和升级可以显式指定 `--version latest`，例如 `oic upgrade bundle:workspace --version latest --restart`。OIC 逐页查找同一发布者、类型、名称、平台和架构下未废弃的三段数字版本，按数值选择最高版本（`1.10.0` 高于 `1.9.12`）。预发布标签、带前导零和非三段版本须填写确切版本。若类型或发布者不唯一，请用 `源名/app/发布者/包名` 或 `源名/bundle/发布者/包名` 指定。省略 `--version` 时仍要求结果唯一。URL 和本地包只能指定确切版本。

| 命令 | 用途 |
| --- | --- |
| `oic config get [section]`、`oic config update --input <patch>` | 查看可见配置或按修订更新获准字段。 |
| `oic registries`、`oic registry add <name> <endpoint>`、`oic registry remove <name>` | 列出、添加或移除可选发行源。管理源需独立授权，移除源保留已装内容。 |
| `oic trust <url> --sha256 <digest>` | 在本机登记经过核实的可信来源和摘要，远程安装无法自行添加信任。 |
| `oic search <keyword> --packages [--registry <name>]` | 在可用 Registry 查找可安装的包与版本。未带该选项的 `search` 查询远端 Service。 |
| `oic install <source> [--sha256 digest] [--version version] [--dry-run] [--run [--name id]] [--set k=v]…` | 来源可为本地清单、获准 URL 或 Registry 包名。普通包加 `--run` 在安装计划中创建并启动实例，默认以包名为实例名。Bundle 自行声明实例，不能带 `--run`。用 `--set` 或 `--input JSON` 填写实例设置或 Bundle 输入。 |
| `oic packages`、`oic inspect <package>` | 查询本机已安装包、来源、版本、配置要求、使用者与诊断。包可用和实例运行分别呈现。 |
| `oic upgrade <package> [source] [--dry-run 或 --restart] [--sha256 digest] [--version version]`、`oic uninstall <package>` | 正在使用的包可先预览升级。默认要求先停止受影响的实例，本机可用 `--restart` 让 OIC 处理停机和重启。卸载会核对引用关系。 |
| `oic validate <app.yaml>` | 静态检查清单、契约和本机所需配置，报告缺失项，不启动 worker。 |
| `oic load <app.yaml>`、`oic reload <instance>`、`oic unload <instance>` | 直接加载本机开发目录，重新读取或卸载对应实例。保留旧版按 App code 操作单实例的兼容入口。卸载实例不删除源文件。 |
| `oic run <package> [--name <name>] [--set k=v]…` | 从已安装包创建并运行实例。相同包可有不同配置与实例身份。启动已有实例用 `app start`。 |
| `oic apps`、`oic app inspect <id>` | 查找本机实例，核对包版本、管理主体、有效配置修订、状态以及 Action 和 Event 登记。 |
| `oic app start <id>`、`oic app stop <id>`、`oic app restart <id>` | 管理单个实例。受工作区等管理者托管的实例应遵守归属和授权，不能绕过管理者改变期望状态。 |
| `oic app configure <id> [--set k=v]…`、`oic app logs <id>`、`oic app remove <id>` | 校验和更新实例设置、查看该实例日志、释放实例。配置变更说明是否需要重启。释放前列出仍在使用的引用。 |
| `oic test <instance.action> --input <input>` | 按本机权限直接验证实例的 Action，可能产生真实效果。该结果只说明本机执行情况。端到端验证另用 `call`。 |

例如在 Windows 上从 `office` 安装 Workspace Bundle 和 Code Mode。示例使用[集成测试](../../../internal/integration/registry_upgrade_test.go)的初始版本和发布者，请按目标源的搜索结果替换。工作区默认只读。给 Code Mode 指定独立、持久且位于安装包之外的绝对目录，用于保存程序及执行记录。

```powershell
oic install office/bundle/official/workspace --version 1.9.0 --set root=F:/Loom --set name=project
oic install office/app/official/code-mode --version 1.9.0 --run --set state_dir=F:/LoomState/code-mode
oic upgrade bundle:workspace --version latest --restart
oic upgrade code-mode --version latest --restart
oic app inspect workspace-manager
oic app inspect code-mode
```

可先运行 `oic upgrade <package> --version <version> --dry-run`。Bundle 名写成 `bundle:<id>`。未指定来源时，OIC 会核对原 Registry 的身份和服务绑定，并按原类型、发布者及包名查找目标版本。预览会下载或缓存核验过的产物，不写入安装计划或改变实例状态。成功结果中的 `version`、`sha256` 标识本次产物，`instances` 列出受影响实例，`requires_stop` 列出实际替换前须停止的实例或所属管理者。不兼容时返回错误，原实例继续服务。

`service_compatible: true` 表示满足当前 Service 的名称与成员约束。`config_check: host_validated` 只覆盖宿主权限和启动帧校验。预览不启动新 worker，无法验证应用私有配置或端口可用性。实际升级可用 `--sha256` 固定预览过的产物。

`--restart` 仅限本机。通过校验后 OIC 只重启受影响且设置为运行的实例，返回 `restarted` 列表。新 worker 启动失败时，OIC 尝试恢复旧包、安装记录和原实例，业务数据由应用管理。原本停用的实例保持停用。服务短时下线会中断在途调用，撤回发布时 OIS 会撤销对应的消费者配对授权。重启后请核对服务发布和消费权限。工作区管理实例先就绪，再恢复子实例，可调用 `list_workspaces` 核对项目状态。

#### 本机复核 Bundle 新增授权

遇到 `delegated scope changed` 时，先核对新旧清单。仅当本机安装的 Bundle 在原授权范围内新增固定设置时，才可使用 `--set` 填写新增输入，预览并确认一次性变更。目录根、目录字段、可用包列表、发布权限、管理服务和实例归属必须一致。不能替换原输入、已有固定设置或用户配置。远程 `upgrade_app` 不接受这项授权。

例如，从原来已启用 `filesystem,shell,skills` 的工作区升级到增加了文件只读开关和 Skills 固定目录的版本。以下示例明确选择只读文件，保留原有终端能力。只读开关仅约束文件应用，终端仍以当前账户权限执行。确认需要文件写入时，在预览前选择 `read_only=false`。

```powershell
$options = @('upgrade', 'bundle:workspace', '--version', 'latest',
             '--set', 'apps=filesystem,shell,skills', '--set', 'read_only=true')
$review = oic @options --dry-run | ConvertFrom-Json
$review | Select-Object version,sha256,requires_stop,delegation_changes | ConvertTo-Json -Depth 12
```

逐项检查 `added_settings` 中的子应用授权和 `added_config` 中的管理实例新增配置。接受后，在同一 PowerShell 会话中执行以下命令。变更前后使用同一组输入，必须同时固定制品摘要和本机预览返回的确认值。制品、原安装回执或管理实例修订改变后须重新预览。

```powershell
oic @options --restart --sha256 $review.sha256 --approve-delegation $review.delegation_approval
oic test workspace-manager.list_workspaces --input '{}'
```

工作区和子实例继续沿用原 ID。新版新增 `directory_info` 或改变读写成员时，工作区的 `binding_revision` 会刷新，请核对新服务成员及修订。

### 本机 CLI 与内置 `oic` 管理 App 对照

| 意图 | 本机 CLI | 目标机 [`oic` 管理 Action](packages.md#oic-management) |
| --- | --- | --- |
| 主机与配置 | `status`、`config get`、`config update` | `get_host`、`get_config`、`update_config` |
| 查看已安装的包 | `packages`、`inspect` | `list_apps`、`inspect_app` |
| 预览和安装 | `install --dry-run`、`install` | `plan_install`、`install_app` |
| 升级与卸载 | `upgrade`、`uninstall` | `upgrade_app`、`uninstall_app` |
| 创建并运行实例 | `run` | `create_instance` 后调用 `start_instance` |
| 查看与管理实例 | `apps`、`app configure`、`app start`、`app stop`、`app remove` | `list_instances`、`update_instance`、`start_instance`、`stop_instance`、`remove_instance` |
| 可选发行源 | `registries`、`registry add`、`registry remove`、`search --packages` | `list_registries`、`add_registry`、`remove_registry`、`search_packages` |

远程入口以实际发布和获授权的 Action 为准。关闭管理 Service 后本机 CLI 仍能安装和修复。`load` 留给本机开发者从源目录直接加载，`run` 使用本机已安装内容。两者都不会把本机文件分发到另一台机器。按计划安装并启用实例时，OIC 可根据[应用声明](service.md#service-declaration)代申请发布。只装包、仅登记实例或只授予管理权都不会直接开放业务调用。

### 消费远端服务

```text
oic services --connection office
oic search read_file --connection office
oic describe project-docs.read_file --connection office
oic call project-docs.read_file --input '{"path":"README.md"}' --connection office
```

例中的 `office` 是已保存的连接名，`project-docs.read_file` 是该连接下已获准的成员。目标 Host、应用实例、绑定修订和路由由授权目录与 OIS 确定。不能通过输入参数改派到另一个 Host。遇到同名或带点号的歧义时，按目录返回的唯一引用定位，无法确定时列出可选项。

| 命令 | 用途 |
| --- | --- |
| `oic services`、`oic search <keyword>` | 列出或搜索当前消费身份可见的 Service 和成员。不会枚举未授权的 Host 或本机待安装包。 |
| `oic describe <service[.action]>` | 查看 Service 或特定成员的说明、输入输出契约、可用性和获准查看的固定来源。 |
| `oic call <service.action> --input <input>` | 按已核验的连接和成员发起调用，返回请求标识与可确认的进展或结果。 |
| `oic listen <service.event>` | 前台接收获准事件，退出时结束本次监听。设备端复用现有 OIC 通道，不需要为每个 App 新建 SSE 连接。 |
| `oic subscriptions` | `items` 列出本 OIC 创建的持久 Action 绑定。`app_subscriptions` 列出同一通道内、本 OIC 获准查看的各 App 运行时订阅与临时监听，含 worker、Service、事件和当前状态。 |
| `oic subscribe <file>`、`oic unsubscribe <id>` | 建立或取消持久 Action 绑定。CLI 退出不撤销持久绑定。运行时订阅由所属 worker 退订，管理员也可用 `ois delete app-subscriptions <id>` 清理。 |
| `oic request <id>`、`oic cancel <id>` | 核对原调用或请求取消。受理取消、确认停止与实际操作结果分别显示。原结果未知时先核对，不能自动新建请求重试。 |

<a id="ois-cli"></a>

## OIS 命令

### 启动与部署

| 命令 | 用途 |
| --- | --- |
| `ois init` | 可选。预先生成启动配置及凭据引用，列出需由部署者提供的依赖。保留已有配置和逻辑身份。 |
| `ois start [--foreground]`、`ois stop`、`ois restart` | 管理本机服务进程。全新单机安装可直接 `start`，自动初始化并默认只监听回环地址。已有部署按原配置启动，迁移失败不得建立空库替代。 |
| `ois status`、`ois logs`、`ois doctor` | 查看当前进程、服务就绪度、日志及配置和依赖检查结果。区分 HTTP、WS/WSS、原生通信及管理能力的状态。 |
| `ois version`、`ois help` | 查看程序版本、协议能力和用法。 |

**首次初始化只创建本机可确定的默认项。** 现行版省略 `server.listen` 时采用 `:25100`，回环地址写入新生成的默认配置。对外开放仍须由部署者明确配置监听、公开地址、受保护的传输和管理授权。单机可使用 SQLite。经 Core 的跨部署原生通信需要可用的 Redis Streams 和受限通信身份。所选模式缺少必需依赖时，诊断须列出缺项，不能将本机接口可用报告为跨部署已就绪。

多 Pod 通过 `ois start --foreground` 启动。同一逻辑部署使用共同的 PostgreSQL 权威库、Core 命名空间、Redis 和一致的身份配置，分别保留自己的运行身份、连接及本地进程控制目录。并发首启协调迁移。`stop` 只停当前进程，逻辑部署的状态通过 `get instances` 等管理操作查询。OIC 重连到其他 Pod 后通道管理与 Core 自动交接归属，使用者无需重新配对或指定处理 Pod。见[目标架构](../architecture/host-events.md#ownership)和[标准接入协议](ois-access.md)。

### 管理资源

管理操作复用 OIS 的管理接口和授权。普通消费授权不能用于管理操作。用户只表达希望接入的设备、要发布的能力、允许的主体和范围，系统维护有效登记、路由、租约、进度与回执。

| 命令 | 用途 |
| --- | --- |
| `ois get <resource>`、`ois describe <resource> <id>` | 列出有权查看的资源或核查单项配置、来源、状态和修订。 |
| `ois apply -f <file>`、`ois delete <resource> <id>` | `apply` 仅用于可写定义，检查修订、引用及管理归属。不得覆盖其他应用托管的 Service。`delete` 也支持清理运行时订阅，可先用 `--dry-run` 验证。 |
| `ois invite --input @host.json --output <secret-file>` | 创建有期限、限定目标和授权范围的接入邀请，供无头设备或自动化引导使用。 |
| `ois approve <pairing-id> --input @approval.json`、`ois reject <pairing-id>` | 不使用浏览器时，管理员也能核对设备、配对码和申请范围，再明确批准或拒绝。 |
| `ois revoke <grant-id>` | 撤销已生效授权，后续请求重新核验。对已发出的操作仍须核对原执行状态。 |
| `ois trace <request-id>`、`ois trace <event-id>` | 按请求追踪受理、派发、子请求和回执，或按事实追踪各订阅的投递结果。只返回获准查看的记录。 |
| `ois doctor <resource> <id>` | 诊断指定资源，定位依赖、授权、固定来源、实际登记、当前持有者或处理进度等问题。 |

| 资源 | 管理边界 |
| --- | --- |
| `hosts`、`apps`、`actions`、`events` | 核查设备、已登记实例、Action 与 Event 成员。登记由宿主上报。查一条事实的处理过程用 `trace`。 |
| `channels`、`services`、`subscriptions` | 显式管理获准维护的通道、发布和订阅定义。配对自动建通道，托管规则自动维护相应发布关系，日常接入不要求逐项 `apply`。 |
| `app-subscriptions` | 管理员用 `ois get app-subscriptions [--limit 1..200] [--cursor <id>]` 分页列出运行时订阅，`describe` 查看来源、授权匹配和最近投递，`delete` 删除指定订阅。详见 [管理接口](ois-api.md#2-管理路由)。 |
| `pairings`、`grants` | 核对待确认申请与有效授权。使用专门的批准、拒绝或撤销操作。 |
| `requests`、`instances` | 核对请求状态和部署中的运行实例。处理记录及归属由协议维护，不能通过配置修改终态、指派 Pod 或伪造回执。 |

例如本机文件读取正常，远端却找不到成员。先在消费端用 `oic services` 确认连接和可见范围，再由管理员检查已配置的 Service 及来源通道。只有已经发起的请求才需要查执行记录。

```text
ois get services
ois describe services project-docs
ois doctor services project-docs
ois describe channels windows
ois trace req-41
```

<a id="cli-options"></a>

## 脚本与诊断约定

| 参数 | 适用范围 |
| --- | --- |
| `--json`、`--help`、`help --json` | 输出可解析结果或帮助。OIS 返回命令、资源和可写类型，OIC 返回用法、标志与前提。 |
| `--input <json>`、`--input @<file>`、`--input -` | 从内联 JSON、文件或标准输入读取一份业务输入。与 `apply -f` 的资源定义、`subscribe` 的订阅定义分开。 |
| `--set <key>=<value>` | 可重复，设置包、Bundle 或实例声明的参数。敏感值使用受支持的凭据引用，不在列表、日志或诊断里回显。 |
| `--dry-run` | 对支持预演的变更只输出校验、计划、影响对象和缺少的权限。无法预演时明确报错，不能转为真实操作。 |
| `--non-interactive` | 禁止提示、读键盘或自动打开浏览器。可使用已有的授权、邀请或由另一端批准的配对。授权不足时返回待办标识或错误，不自动同意。 |
| `--connection <name>` | 选择已保存的连接。只有一个适用对象时可省略。多个目标且无明确默认时不猜测。 |
| `--limit <n>`、`--cursor <cursor>` | 对分页查询限制数量、接续同一次授权视图。游标失效时提示重新查询。 |
| `--request-id <id>` | 对支持请求关联的操作指定稳定请求标识。未指定时自动生成。重复使用同一标识时核对主体、目标、修订、参数和执行约束，冲突时拒绝。 |

脚本应区分本机进程启动、包安装、实例就绪、登记完成、获准访问、请求受理和执行终态。结构化错误至少区分错误码和说明，按需附目标、请求标识、可否重试及恢复建议。参数不适用、权限不足和请求失败时返回非零退出码。诊断及错误均不得泄漏令牌、连接密钥或未授权材料。

### 联验要点

- **空机和旧机。** 新装单机按首次接入示例完成授权、安装和调用。旧配置与加载记录升级后保持身份和实例关联。无头机器不依赖交互式桌面。
- **两条管理路径。** 本机 CLI 与获授权的内置 `oic` 管理 App 对同一 Host 操作，查询到同一包与实例状态。只获得消费或接入权的调用者不能远程安装。卸载使用中的包应指出引用者。
- **切换与追踪。** 在两台 OIS 实例间迁移设备连接，保留连接名、Service 和授权。按请求标识追踪两次读取的实际派发与回执。若发生回执丢失，`request` 与 `trace` 对同一次执行给出一致的可确认状态。
