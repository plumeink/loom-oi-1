# OIS 与 OIC 配置参考

本文说明 OIS/OIC 常用 YAML 字段、访问配置和持久化规则。完整字段见 [OIS 配置](../../../internal/ois/config.go)和 [OIC 配置](../../../internal/oic/config.go)。App YAML 的 `runtime`、Action Schema 与映射见 [App runtime](app-runtime.md)；`app_config` 中终端 App 的具体字段见[终端 Actions](terminal-actions.md)。命令见 [CLI](cli.md)，资源管理接口见 [OIS API](ois-api.md)。

Filesystem 和 Browser 的配置由各自的 worker 使用，`content.v1` 在连接时协商。其配置归属见下文“扩展版官方 App 的部署配置”，完整字段、清单和 OS 样例见[官方 oiapp 参考](oiapps/README.md)。

## 配置来源与路径

| 内容 | 当前权威来源 | 变更生效方式 |
|---|---|---|
| OIS `server`、`admin`、`state_dir` | OIS 启动 YAML | 修改后重启 OIS。 |
| OIS channels、services 及兼容的 tools、vmcps | 首次从 YAML 导入。使用 Core 时另核对[共享状态](../../../internal/ois/shared.go)，不能只复制原 `server.data_file` 迁移部署 | 用管理 API 更新；正常重启不会用 YAML 覆盖。 |
| OIC Host、通道、OIS 接入及 `app_config` | OIC 启动 YAML | 修改后重启 OIC。 |
| OIC 包、安装计划、实例、Registry 与来源信任 | [`state_dir/device.json`](../../../internal/oic/management.go) 和宿主保存的包内容 | 本地 CLI 或获准的内置 `oic` 管理 App 修改，重建时保留整个状态目录。 |
| OIC 通过 `load` 加载的 App 集合 | `state_dir/loaded.json` | `oic load/unload` 修改；启动时按保存路径重新加载。 |
| App 定义与实现文件 | 本机 App 包 | 已加载定义有变化时先卸载再加载；重启也会读取保存路径上的当前定义。 |

CLI 的 `--config` 和 `load` 参数相对执行 CLI 时的当前目录解析。OIS 的状态目录、数据文件、证书/私钥，以及 OIC 的状态目录、CA 文件，相对各自配置文件目录解析。App 内 runtime 程序路径规则见 [App runtime](app-runtime.md)。`app_config` 内部值由 App 解释，OIC 不统一替换路径或插值环境变量。

这里的环境引用字段存放的是**变量名**，不是 Token 本身。当前没有通用 `${ENV}` YAML 插值。设置环境变量后应从该环境启动服务；改变调用者的环境不会修改已运行服务的环境。

<a id="deployment"></a>

## 部署与管理配置

[独立部署](../architecture/system.md#deployment)支持不同初始化路径。`ois init` 生成回环监听、本地 Core 和 `admin.token_file`。安装脚本使用[发行模板](../../../scripts/standalone/server.yaml.in)与本地生成的凭据。Compose 使用容器网络和 Redis。以下字段的默认值用于手写配置，不能倒推出发行目录实际配置。

- 手动引导脚本或 Compose 初始化任务复用[设备管理命令](cli.md#target)。复用已有身份及持久记录，先确认 OIS 就绪，再按设备授权配对。首次无人值守接入需有受限邀请或预授权，缺少时返回待办。不要把一次性凭据写入示例配置或日志。
- 独立 OIC 按逻辑 OIS 分开保存连接、Host 与通道绑定、凭据引用和已核准范围。本机安装、实例和初始化记录由宿主持久保存。容器重建后恢复这些记录，同一部署不为每次启动重复创建实例。容器内的 OIC 只能管理它实际获准访问的环境。
- 内置 [`oic` 管理 App](packages.md#oic-management)与本机 CLI 共用配置。远程读写仅涉及获准字段，读取脱敏，更新核对修订与归属。信任策略、管理权限与秘密材料不能由普通配置更新改写。工作区项目定义仍归 `workspace` 应用。
- 初始可不配 Registry。安装源可为本地交付目录或可信 URL，后续可按权限增减官方或私有源。跨环境分别核实[发行源和取件授权](packages.md#distribution)，与设备管理连接相互独立。

## OIS 字段

### 顶层

| 字段 | 类型 / 默认 | 说明 |
|---|---|---|
| `version` | integer；省略或 `0` 按 `1` | 当前只支持版本 `1`。 |
| `state_dir` | string；`.ois` | CLI 控制、锁和后台日志目录。 |
| `server` | object | 监听、公开地址、数据路径和期限，见下表。 |
| `admin` | object；省略 | 管理接口认证。 |
| `channels` | map；空 | 首次导入的通道，以 channel ID 为键。 |
| `services` | map，默认空 | 首次导入的 Service，以 Service ID 为键。成员、访问规则和发布选项见 [Service 契约](service.md)。 |
| `core` | object，可选 | 本地或跨进程传输、存储和端点。字段组合见下文。 |
| `subscriptions` | map | 固定事件到 Action 的[绑定](../architecture/host-events.md#action-binding)。`source.service/event`、`target.service/action`、`credential_env` 和可选 `input_mapping` 见[定义](../../../internal/ois/events.go)。 |
| `workspaces` | object，可选 | 旧工作区路径的消费凭据及 Host 映射，见下文。 |
| `tools` | map；空 | 旧格式的消费工具，以工具名为键。 |
| `vmcps` | map；空 | 旧格式的发布配置，以 vMCP ID 为键。首次导入时展开为 Service。 |

原有工作区可通过配对授权，也可用 `workspaces.credential_env` 指向工作区执行令牌。`workspaces.management_credential_env` 用于现有内置管理模式的管理入口。旧版 `workspaces.service_ids` 将 Host ID 映射到首次创建时的托管 Service ID，已有归属优先。这些字段只说明[现行工作区协议](ra-workspaces.md#legacy)。新项目通过[通用托管发布](service.md#managed-publication)传递管理 App 的声明，无须为新类型在 OIS 增加专用配置。

OIS 对已定义结构拒绝未知 YAML 字段；`input_schema` 是可扩展的 Schema 对象，不受固定配置结构的字段枚举限制。

### Core 与共享部署

- `core.local: true` 使用单进程 SQLite，不能同时配置 Redis、共享库或 peers。未配置 Core 的普通 HTTP/MCP 部署不能据此使用事件流。
- 跨进程部署设置 `core.realm`、`core.endpoint` 和 `core.redis_url_env`。数据库默认使用 `server.data_file` 加 `.core.db`，共享 PostgreSQL 用 `core.database_env` 指向连接环境变量。多实例用同一部署命名空间和持久库，各自持有本机控制目录。见[传输和存储初始化](../../../internal/ois/native.go)。
- `core.peers.<peer>` 可设置 `channel`、`key_env`、`consumer_token_env`、`redis_url_env` 和 `forward_caller`。允许[调用者透传](ois-access.md#caller)的 peer 须使用独立密钥，不能同时向消费端分发这份材料。

### server 与 admin

| 字段 | 类型 / 默认 | 说明 |
|---|---|---|
| `server.listen` | string；`:25100` | 主 TCP 监听地址。未配置旧 TLS 字段时是 HTTP。 |
| `server.host_loopback_peer` | 可选，单个精确 IP | 容器端口仅发布到宿主回环时，可指定 OIS 实际看到的宿主 bridge 网关 IP。只有来自该 IP 且 HTTP Host 是回环地址的请求可使用本机配对传输。TLS、管理员与 Service 的授权规则不变。不要在对外发布的端口或将外部客户端统一转发为该 IP 的代理上启用。 |
| `server.public_url` | string；根据主监听推导 | 主入口 origin。仅允许匹配监听协议的绝对 `http://` 或 `https://` 地址，不含用户信息、路径、query、fragment；末尾 `/` 被移除。用于返回 MCP endpoint 和检查 Origin，不改变实际监听。 |
| `server.tls_cert` | string；空 | 兼容字段：主监听使用的 TLS 证书链文件。 |
| `server.tls_key` | string；空 | 兼容字段：主监听使用的对应私钥。必须和 `tls_cert` 同时设置。 |
| `server.https` | object；省略 | 在 HTTP 主监听外增加一个 HTTPS 监听；不能和 `tls_cert/tls_key` 混用。 |
| `server.https.listen` | string；`:25101` | 附加 HTTPS 监听地址，必须与主监听地址不同。 |
| `server.https.public_url` | string；根据 HTTPS 监听推导 | HTTPS origin，规则同主公开地址，但协议必须为 `https`。 |
| `server.https.cert_file` | string；启用 `https` 时必填 | PEM 证书及中间证书链。 |
| `server.https.key_file` | string；启用 `https` 时必填 | 对应 PEM 私钥。 |
| `server.data_file` | string；`data/ois-state.json` | 通道、Service 和兼容资源的持久 JSON 文件；相对配置文件，而不是相对 `state_dir`。 |
| `server.allowed_origins` | string array；空 | 除主公开 origin 和已配置 HTTPS origin 之外，允许的 HTTP Origin 列表；按完整 origin 匹配，不支持通配规则。没有 Origin 的请求不因此被拒绝。 |
| `server.request_timeout_ms` | integer；`60000` | 单次服务端执行请求期限，必须大于 `0`；不是命令进程最长运行时间。 |
| `server.heartbeat_interval_ms` | integer；`10000` | OIS 通道心跳间隔，必须大于 `0`。 |
| `server.heartbeat_timeout_ms` | integer；`30000` | OIS 等待通道消息的读期限，必须大于心跳间隔。 |
| `admin.token_env`、`admin.token_file` | string，互斥 | 管理凭据的环境变量名或文件路径。两者都未设置才允许无管理 Token，引用不存在或为空会启动失败。 |

三个期限字段的 `0` 也按默认值处理。监听 host 为空、`0.0.0.0` 或 `::` 时，自动推导的公开地址使用 `localhost`；远程部署应显式填写客户端可达的 `public_url`。OIS TLS 最低版本为 TLS 1.2。证书加载或任一监听绑定失败会导致启动失败，不自动降级为 HTTP。

OIC 当前固定每 10 秒发送心跳，30 秒未收到通道消息即重连；它没有对应可配字段。修改 OIS 心跳参数不会同步改写 OIC 的这两个值。

### 通道、Service 与兼容配置

channel ID、Tool 名、vMCP ID、`expected_host_id`、source 中 App/Action 名使用 `^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`。资源映射的键就是资源标识，无需再写 `id` 或 `name` 字段。

| 字段 | 类型 / 默认 | 说明 |
|---|---|---|
| `channels.<id>.description` | string；空 | 通道描述。 |
| `channels.<id>.expected_host_id` | string；必填 | 此通道允许声明的固定 Host ID，必须与接入 OIC 的 `host.id` 一致。 |
| `channels.<id>.credential_env` | string；空 | 此通道的 Bearer Token 环境变量名；空表示匿名接入，但仍检查 Host/Channel 绑定。 |
| `channels.<id>.management_actions`、`management_credential_env` | 可选 | 配对和发布内置 `oic` 的管理成员及对应访问范围。 |
| `channels.<id>.publish_services`、`publish_credential_env`、`managed_apps` | 可选 | 允许的托管发布、凭据与受信管理实例。具体核对见[发布实现](../../../internal/ois/publications.go)。 |
| `channels.<id>.app_consumers`、`delegate_actions` | 可选 | 按 App 配置 `services`、默认 `credential_env` 和各 Service 的 `credentials`，单列允许[受限委托](ois-access.md#delegation)的 Action。 |
| `tools.<name>.description` | string；空 | 暴露给消费者的工具说明。 |
| `tools.<name>.input_schema` | object；必填 | 暴露给消费者的参数 Schema；可使用 JSON Schema 字段。OIS 不以它对比或强制统一 App Schema，也不据此执行完整参数验证。 |
| `tools.<name>.source.channel` | string；必填 | 必须引用现有 channel。 |
| `tools.<name>.source.app` | string；必填 | 目标 App code。 |
| `tools.<name>.source.action` | string；必填 | 目标 Action 名。 |
| `vmcps.<id>.tools` | string array；空 | 暴露的 Tool 名称集合；只能引用现有工具，不能重复。 |
| `vmcps.<id>.access.credential_env` | string；空 | 此 vMCP 消费者的 Bearer Token 环境变量名。 |
| `vmcps.<id>.access.require_https` | boolean；`false` | 是否要求 MCP 与 REST 执行请求实际通过 TLS 到达 OIS。设为 `true` 前必须已经配置 HTTPS 监听。 |

每个 Tool 固定绑定一个 `(channel, app, action)`，业务调用不再输入 Host 路由参数。同一通道同时只接受一个在线 OIC；匿名配置也会执行 `expected_host_id` 校验和重复连接检查。当前没有由用户配置的 Host 路由、负载均衡或自动换目标字段。

管理 API、OIC 通道、管理成员、普通 Service 消费与代调用分别核权。通道和 vMCP 引用的环境变量不在导入时强制解析，但认证时必须有非空值且与请求 Token 匹配；引用存在但值缺失不会回退匿名。管理 API 修改和引用约束见 [OIS API](ois-api.md)。

### 一个 App 使用多套 Service 凭据

以下配置允许 `rules` 用 `FEED_TOKEN` 订阅 `feed`，用 `STORE_TOKEN` 调用 `store`，用默认凭据访问 `search`。

```yaml
app_consumers:
  rules:
    services: [feed, store, search]
    credential_env: SEARCH_TOKEN
    credentials:
      feed: FEED_TOKEN
      store: STORE_TOKEN
```

`services` 决定授权范围。只有未在 `credentials` 中单列的 Service 才使用默认凭据。引用的变量未设置或值为空时，该 Service 无法访问，其他 Service 仍可用。所有 Service 均已单列时可省略默认凭据。

目录、主动调用和运行时订阅按实际 Service 取凭据。App 创建的事件到 Action 绑定分别核验事件来源和 Action 目标。通过 `app_consumers.oic` 使用命令行时，请为不同调用分配不同的请求 ID。状态查询和取消若在多个凭据下找到相同 ID，返回 `REQUEST_CONFLICT`，不会取消其中任何一项。

## OIC 字段

| 字段 | 类型 / 默认 | 说明 |
|---|---|---|
| `version` | integer；必填 `1` | OIC 与 OIS 不同，省略版本会失败。 |
| `host.id` | string；必填 | 当前机器声明的 Host ID；必须匹配 OIS 通道的 `expected_host_id`。 |
| `host.name` | string；空 | 本机展示名称；OS 和架构由运行进程自动登记，不是配置项。 |
| `local_only` | boolean | 只用本机或具名连接时可跳过主连接校验。 |
| `connections` | map | 按名称保存额外的[连接信息](../../../internal/oic/profiles.go)，分别指定 URL、凭据引用、预期实例、通道与允许的管理操作。 |
| `management` | object | [本机策略](../../../internal/oic/management.go)包括 `actions`、`instance_fields`、`instance_managers`、`trusted_packages`、`registries`、`registry_services` 和 `registry_credentials`。 |
| `channel.id` | string，主连接必填 | OIS 中已创建的固定通道。 |
| `ois.url` | string，主连接必填 | OIS HTTP/HTTPS origin 或完整 WS/WSS 通道地址，具体派生规则见下文。 |
| `ois.credential_env`、`ois.credential_file` | string | 主连接的凭据引用，另有 `instance_id` 核对预期部署。 |
| `ois.ca_file` | string；空 | HTTPS/WSS 额外信任的 PEM CA 证书集合；相对 OIC 配置文件。 |
| `state_dir` | string；`.oic` | 本地控制、App 加载记录与诊断日志目录。 |
| `workspace_roles.<code>` | object，可选 | 现行固定 App 的工作区声明。可指定 `role`（`files`、`terminal` 或 `skills`）和 `project` 标签，`disabled: true` 可停用。项目标签不改变实际目录。 |
| `workspace_manager` | object，可选 | 存量内置管理模式的 `environments`、`packages`、`default` 等配置见[运行示例](../../../apps/workspace/README.md)。新装由 [Bundle](packages.md#bundle) 向独立管理实例传递初始配置，项目的后续修改保存在管理 App 中。 |
| `app_config` | map；空 | 以 App code 为键的本机配置，每个值必须为对象。 |
| `app_config.<code>` | object | 在 worker 启动时作为 `start.config` 交付给该 App；内容由 App 定义，OIC 不识别 Bash/PowerShell 分支。 |

`ois.url` 支持 `http`、`https`、`ws`、`wss`。HTTP 转为 WS，HTTPS 转为 WSS；无路径或仅 `/` 时补上 `/api/v1/oic/connect`，非空路径保持原样。URL 必须包含 host，不能携带用户信息、query 或 fragment。

HTTPS/WSS 未设置 `ca_file` 时使用正常系统信任根。显式 CA 文件扩充信任根，不关闭证书名称、有效期或证书链检查；使用公共 CA 通常无需设置它。HTTP/WS 配置 `ca_file` 是配置错误。登录配对须另核对 [OIC 的连接规则](../../../internal/oic/pairing.go)。

显式配置 `ois.credential_env` 而变量缺失、为空或全为空白时，连接失败且不会匿名重试；错误可见于 OIC `status.last_error`。OIC 进程仍会重试连接，因此不能仅凭 `start` 成功判断认证成功。未配置引用时，即使进程环境中存在其他 Token 变量，也不会自动发送它们。App worker 使用受控环境，不直接继承 OIC 的通道凭据。

## 扩展版官方 App 的部署配置

| 配置放置位置 | 谁设置、何时生效 |
| --- | --- |
| App 包中的 `app.yaml` | 发布方为每个 Action 声明输入、handler 和可选的 `result_format`。两个图像 Action 用 `content.v1`，23 个常规 Action 缺省 `json`。早期不识别该字段的 OIC 会拒绝相关清单。 |
| `oic.yaml` 的 `app_config.<app.code>` | 提供方以本机路径设置 Filesystem 工作根、读写模式和受控预算，设置 Browser 私有状态目录、可授权的持久 profile 和预算。OIC 在 `start.config` 传给对应 worker。Windows 和 Linux 使用相同的 Action 名和 handler，各自部署匹配平台的包。 |
| `ois.yaml` 或管理 API 中的 Tool 和 vMCP | 每个 Tool 固定绑定 `(channel, app, action)` 并发布消费端 `input_schema`，vMCP 选择暴露哪些 Tool。加载 App 和登记快照都不会创建这些资源。OIS 无需为图像增设配置项，`result_formats` 在协议握手中协商。 |

**实例和路径。** 每个 Filesystem 实例固定一个 `root`，只读实例由 worker 执行 `read_only` 检查。为第二个根赋予独立 `app.code`、`app_config` 和 Tool 来源，例如 `filesystem-assets`。Browser 的 `state_dir`、持久 profile 设在私有目录，避免与 Filesystem 可访问根或其他可访问目录重叠。消费者仅可提交已授权的 profile 别名。每个 App 的字段约束见 [Filesystem](oiapps/filesystem.md) 和 [Browser](oiapps/browser.md)。

**凭据与会话归属。** 保持管理、通道和消费者三个独立范围。以授权样例为例，OIS 进程读取 `OI_DEMO_ADMIN_TOKEN`、`OI_CHANNEL_TOKEN`、`OI_WORKBENCH_TOKEN`。OIC 用通道凭据接入，消费端用 `OI_WORKBENCH_TOKEN` 的值访问 `workbench`。OIS 注入 `access_identity = consumer:workbench:OI_WORKBENCH_TOKEN` 和 `instance_ref = workbench`，其中后缀是凭据引用的**变量名**。Browser `profiles[].allowed_callers[]` 核对这两个字段，同一 vMCP 和凭据引用的所有客户端共享此主体。匿名 vMCP 生成 `anonymous:<instance_ref>`，含登录态的 profile 默认不授权匿名主体。多个主体显式获准共用一个 profile 时，也共享该站点保留的登录状态。

Filesystem 游标和 Browser 会话句柄绑定可信主体、实例引用与 worker 进程。`access_identity`、`instance_ref` 由 OIS 从已认证的执行请求生成，业务参数无法改写这些值。OIS 经当次授权调用转发预览，持久状态继续只管理通道、工具和 vMCP 配置。两份 OS 样例是同一逻辑通道的替代部署。要让两台机器同时在线，为它们分配独立通道和 Tool 绑定。

## 手写配置示例 · HTTP 且无 Token

仅用于隔离环境验证。此示例省略了 TLS 和三个范围的凭据，与 `ois init` 生成的回环监听和管理员凭据不同。四工具配置见仓库 [OIS 样例](../../../examples/ois.yaml)。

```yaml
version: 1
state_dir: ./state/ois
server:
  listen: ':25100'
  public_url: http://ois.example.test:25100
  data_file: ./state/ois/config.json
channels:
  linux-151:
    expected_host_id: linux-151
services:
  workbench:
    publish: {mcp: true}
    actions:
      - name: linux_exec_command
        source: {channel: linux-151, app: shell, action: exec_command}
```

对应 OIC 接入配置片段如下，运行 Shell App 时还需设置本机 `app_config.shell` 并执行 `oic load`：

```yaml
version: 1
host: {id: linux-151, name: Linux151}
channel: {id: linux-151}
ois:
  url: http://ois.example.test:25100
state_dir: ./state/oic
```

Agent 使用 `http://ois.example.test:25100/mcp/workbench`，不需要认证头或 CA。匿名模式下同一 Service 的调用共享 `anonymous:<service-id>` 消费身份；随意附加 Bearer 字符串不会创建新身份。

## 显式启用 HTTPS 或 Token

HTTPS 与 Token 相互独立：可以各自启用，也可以同时启用。附加 HTTPS 监听的配置片段：

```yaml
server:
  listen: ':25100'
  public_url: http://ois.example.com:25100
  https:
    listen: ':25101'
    public_url: https://ois.example.com:25101
    cert_file: ./tls/fullchain.pem
    key_file: ./tls/privkey.pem
```

证书申请、更新和客户端信任由部署方管理，OIS 不自动申请证书。若使用兼容的 `tls_cert/tls_key`，则主监听本身改为 HTTPS-only，主 `public_url` 也必须用 HTTPS，不能再同时配置 `server.https`。

下面是三个范围的 Token 引用及 Service 强制 HTTPS 的字段片段，实际 Token 不写入 YAML：

```yaml
admin:
  token_env: OIS_ADMIN_TOKEN
channels:
  linux-151:
    expected_host_id: linux-151
    credential_env: LINUX_CHANNEL_TOKEN
services:
  workbench:
    actions:
      - name: linux_exec_command
        source: {channel: linux-151, app: shell, action: exec_command}
    publish: {mcp: true}
    access:
      credential_env: WORKBENCH_TOKEN
      require_https: true
```

OIC 对应设置 `ois.url: https://ois.example.com:25101` 和 `ois.credential_env: LINUX_CHANNEL_TOKEN`；私有 CA 时再配置 `ois.ca_file`。消费者对该 Service 发送 `Authorization: Bearer <token>`，管理 API 使用管理范围的 Token。OIS/OIC 两端通道环境变量名可不同，但实际值必须匹配。

`require_https: true` 的 endpoint 使用配置的 HTTPS origin，HTTP 调用被拒绝为 `HTTPS_REQUIRED`。未要求 HTTPS 时，返回主入口的 endpoint，同一 Service 也可经已配置的 HTTPS 入口访问。TLS 判断依据是 OIS 实际连接，不信任 `X-Forwarded-Proto`；当前配置不会把代理转发头视作 HTTPS 证明。

## 持久化与切换访问策略

文件模式下，首次启动且 `server.data_file` 不存在时，OIS 校验 YAML 中的通道、Service 和兼容的 tools/vmcps 配置后写入该文件。文件已存在时读取其中资源；解析或校验失败会阻止启动，不改用 YAML 重建。管理 API 更新通过临时文件写入并替换持久文件；保存的是凭据**引用名**，不解析写入实际 Token。

启用 Core 后同时核对[共享存储](../../../internal/ois/shared.go)与[命名空间](../architecture/host-events.md#ownership)。同一部署的副本必须使用同一权威状态，单独复制本机文件不能恢复共享注册和处理进度。

已导入资源的 Token 引用或 `require_https` 必须通过管理 API 修改，单改启动 YAML 的同名资源再重启没有覆盖效果。启用 HTTPS 时先配置监听；移除 HTTPS 监听前，先解除所有持久 vMCP 的 HTTPS 要求，否则 OIS 会拒绝启动。删除某凭据环境变量前应处理所有仍引用它的资源，避免这些资源认证失败。变更在线通道的 Host 或凭据引用前须先停相应 OIC。

OIC 的 `loaded.json` 只保留加载路径和 App code；重启重新加载 App，不恢复 worker 内存、命令执行或旧 `session_id`。加载/卸载及失败恢复规则详见 [CLI](cli.md)。

本地 CLI 的回环控制 Token 始终由程序自动生成和管理，与以上可选认证范围独立；配置匿名 HTTP 访问不会关闭本地控制认证。

## 实现与样例

- [OIS 配置解析及持久化](../../../internal/ois/config.go)、[访问与 Origin 检查](../../../internal/ois/server.go)。
- [OIC 配置解析](../../../internal/oic/config.go)、[URL、CA 与认证连接](../../../internal/oic/connection.go)。
- 完整样例：[OIS](../../../examples/ois.yaml)、[Linux OIC](../../../examples/oic.linux.yaml)、[Windows OIC](../../../examples/oic.windows.yaml)。样例里的机器地址、shell 路径和工作目录需按实际部署替换。
