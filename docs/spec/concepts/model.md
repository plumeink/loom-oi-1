# 概念与标识

OI 让应用和 Agent 发现、调用和订阅获准的跨设备能力。服务端按固定来源发布 Service 成员。HTTP API 与 MCP 提供调用入口，SSE 只向外推送事件，原生接入可经 Core 传递命令与回执。整体关系见[架构](../architecture/system.md)。

## 组成

| 概念 | 定义与职责 | 当前标识或组织方式 |
| --- | --- | --- |
| oi / loom-oi | 连接消费者与不同机器上的受控能力 | OIS、独立 OIC、OIC SDK 与 OIApp |
| OIS | 核验来源、发布、授权与路由，管理连接和订阅 | 由 `ois` 启动，逻辑部署可有多个进程 |
| 独立 OIC | 受控侧宿主，连接 OIS，管理设备、包、实例与 worker，转交调用和事件 | `oic` 启动的进程，内置设备管理能力 |
| Host | 实际承载 OIC 和 App 的宿主机 | 本地显式配置 `host.id`。消费方可用展示信息区分设备，OIS 依据固定通道路由 |
| 通道 | OIS 核准的逻辑接入身份，设备侧可通过配对建立 | `channel.id`；OIS 配置 `expected_host_id`，一条通道只接受一个活动连接 |
| App / oiapp | 提供 Action、发布事件或主动消费的应用，独立包包含 YAML 和相应实现 | 本地 `app.code`，例如 `shell`、`filesystem` |
| Action | App 内可调用的操作，声明本地输入及执行入口 | `actions` 的键，例如 `exec_command`；在通道和 App 范围内定位 |
| runtime / worker | runtime 声明启动方式；worker 是 OIC 按该配置托管的实际进程 | 通过 stdin/stdout 上的 JSON Lines 接受调用 |
| Service | 按固定来源发布 Action 或 Event，设置访问规则和 MCP 发布选项 | 例如 `/mcp/workbench` |
| Action 成员 / MCP Tool | 在 Service 内以唯一发布名引用一项 Action | `source.channel/app/action`，例如 `linux_exec_command` 指向 `linux-151/shell/exec_command` |
| vMCP | beta 的兼容发布配置，导入后展开为同 ID 的 Service | 仍在旧管理接口下维护的资源见 [Service 兼容规则](../reference/service.md) |

Host 承载 App，App 组织 Action。Host 和 Action 登记视图来自 OIC。Service 可发布多台 Host 的 Shell 成员，每次调用只派发到该成员的固定通道。

“Node”不作为 Host 的别名。未来若引入逻辑节点或负载池，需要单独定义；当前没有该实体。

### 接入、订阅与通道归属

| 概念 | 在 OI 中的含义 |
| --- | --- |
| OIS 标准接入协议 | 宿主与 OIS 之间的登记、调用、事件、订阅与回执约定。WS/WSS 和 Core 是传输选择。 |
| OIC SDK | 该协议的官方实现。独立 OIC 复用 SDK 并托管本机 worker。已有宿主可以嵌入 SDK 注册自身处理函数。 |
| 逻辑通道 | OIS 维护的稳定接入身份，绑定获准宿主。可对应设备的有效 WS 连接或已配对的逻辑端点。连接代次、进程名与传输方式不进入 Service 成员标识。 |
| App 实例 | 在通道内稳定登记的能力集合。可由独立 OIC 托管，也可由宿主进程直接提供。 |
| Event 与 Event 成员 | App 声明能够上报的事实类型。OIS 将获准的来源按发布名纳入 Service，消费者按可见范围订阅。[发布边界](../reference/service.md#event-members) |
| Subscription | 持续有效的逻辑消费关系，包含来源范围、消费身份、修订和处理位置。目的地可为支持事件的 App、受权外部接收者或已有 Action。 |
| Action 绑定 | 一种订阅投递方式。OIS 用获准的事实正文生成正常调用，旧 worker 仍只接收原有协议。 |
| Ownership | 进程暂时独占一项资源的关系，例如 OIS 实例持有设备通道的 WS 连接。无独占资源的共享收件端点可由同组实例竞争处理。 |
| 事实、命令、回执 | 一项已发生的变化、一次要求目标处理的请求、推进该请求的结果或进度。来源事实 ID、命令请求 ID 和设备调用 ID 各自独立。 |

同一个 App 可以提供 Action、发布 Event，或者只主动订阅和调用。接入方式见[标准协议](../reference/ois-access.md)、[目标架构](../architecture/host-events.md)和[清单扩展](../reference/app-events.md)。

### 应用从分发到使用

| 概念 | 可据此判断什么 |
| --- | --- |
| App 包 | 一个可以单独安装的应用版本，带清单和对应平台的运行产物。同包可有多个实例 |
| Bundle | 声明包组合、安装输入和待初始化实例的交付清单。留存安装记录，没有运行时身份 |
| Registry | 可选的应用源 OIApp，维护可分发版本、清单、发布者与产物引用。与列出可调用成员的 OIS 目录各自维护不同数据 |
| 内置管理 App `oic` | 独立 OIC 在进程内提供的管理入口。远程经本机获准的管理 Service 调用，和本地 CLI 共用宿主的配置、包、实例和源管理逻辑。包管理器是宿主内部模块，无独立 worker |
| Metadata 与 Capability | 提供者可以用 `metadata.capabilities` 指明自己遵循的接口和版本。解释权在契约双方。标识本身不说明实例归属、是否就绪或谁能调用 |
| 托管 Service | 获准管理实例按实际成员提出发布意图，OIS 保存可信管理主体、固定来源、授权和修订。管理关系不随通道的当前连接进程变化 |

[分发与安装](../reference/packages.md) · [托管发布与元数据](../reference/service.md#managed-publication)

### 工作区目标中的身份

[工作区管理与执行契约](../reference/ra-workspaces.md)由 Workspace OIApp 和 RA 工作区插件解释。一个 Host 上的管理 App 持有多个工作区定义。一个工作区以稳定 ID 标识，选择执行环境与 App 包。包可复用，每个项目中的实际实例独立登记。管理 Service 面向这些定义，执行 Service 每个工作区一份，发布该项目可用的实例成员。工作区名称、消费方的目标别名与磁盘路径均不承担身份识别。

## 两侧 Schema

OIS 的 Tool 输入 Schema 用于消费侧说明，本地 App 的 Action Schema 用于执行参数适配。二者由各自负责的一侧维护，登记不会自动覆盖中心定义，加载也不要求两份 Schema 相等。

`handler` 表示 worker 中处理操作的入口名，省略时取 Action 名；它不是可由消费者传入的任意命令。调用的 `arguments` / `input` 是业务参数，不能覆盖可信身份、固定通道或 runtime。具体规则见 [App 描述与运行协议](../reference/app-runtime.md)。

## 调用、执行和协议会话

| 标识 | 含义与范围 |
| --- | --- |
| `call_id` | 一次调用的关联标识；每次 `exec_command` 或 `write_stdin` 请求各自获得调用 ID。有限周期去重不等于跨重启恰好执行一次。 |
| `session_id` | 终端 App 管理的一次持续命令执行，绑定原 App worker 和可信访问范围；用于后续输入或读取。 |
| `Mcp-Session-Id` | MCP 初始化及后续 HTTP 请求使用的协议会话标识；不是终端执行句柄。 |
| `context.access_identity` / `context.vmcp_id` | OIS 建立并传递的消费身份及 vMCP 范围，不能从业务参数中声明。 |

匿名消费者在同一 vMCP 内共享 `anonymous:<vmcp_id>` 身份，随意附加 Bearer 内容不会产生独立用户。共享凭据也不自动把多个 Agent 分成不同用户。`session_id` 本身不是凭据。

新 `exec_command` 创建独立执行，不自动继承此前命令的工作目录和环境变量；持续交互通过原句柄接续同一执行。执行结果和期限见[终端 Action](../reference/terminal-actions.md)。

### Filesystem 与 Browser 扩展中的标识

下列语义已封板，随新 App 实现。消费端应按提供该标识的 App、实例和可信身份使用它。

| 标识 | 含义 |
| --- | --- |
| Filesystem 的 `revision`、`cursor` | revision 描述完整文件原始字节的版本，供条件写入核对。游标由实例签发，在原调用范围续读文本或目录页。 |
| Browser 的 `session_id`、`tab_id` | Browser worker 拥有会话及其标签。会话属于可信身份与 vMCP，调用一个页面需同时给出两个 ID。终端中的同名字段指向命令执行。 |
| Browser 的 `document_id`、`snapshot_id`、`ref` | 标识标签中的文档、一次语义观察以及该次观察捕获的特定元素。导航或页面更新会影响引用的有效性。 |
| Browser 的 `operation_id` | 查询已经发起的页面操作，例如用独立调用处理弹窗后查回原点击结果。一次 OI 调用仍由 `call_id` 标识。 |

权限及失效条件见 [Filesystem 契约](../reference/oiapps/filesystem.md)和 [Browser 契约](../reference/oiapps/browser.md)。

## 就绪与可用

- 本地 ready 表示相关 worker 已完成初始化并支持对应 handler。
- registered 表示当前能力快照已获得 OIS 的登记确认；本地加载成功时，中心登记可以仍为 pending。
- available 需要固定通道在线、完成当前登记且相应 App/Action 当前就绪。断线后保留的登记是旧快照，不能证明当前可执行。

状态查询仅代表查询时刻；真正调用仍需检查对应绑定和依赖。完整查询字段见 [OIS API](../reference/ois-api.md)。
