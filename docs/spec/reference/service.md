# App 实例发布与调用

<a id="instance-publication"></a>

## 实例自动发布契约

**发布单位是运行中的 App 实例，最小可授权项是它的 Action 或 Event。** OIS 删除 Service、托管 Service 和 vMCP 的定义、管理接口、别名与调用字段。用户无需给每个 App 再建一个入口。下文用 Browser、Workspace 和外部 MCP 客户端说明同一套规则。[目标验收](../goals/service.md#instance-acceptance) · [项目绑定](ra-workspaces.md#ra-selection)

### 从部署到消费

- [OIS 配置](../../../examples/ois.yaml)的 `instance_grants` 按 `channel` 与 `app` 指向一台 Host 的具体实例。每项指定独立消费凭据，选择 `actions`、`events` 或显式 `all: true`。重复授权、空范围以及整项与指定成员混填均拒绝。未授权的登记不会出现在该消费者目录中。
- `GET /api/v1/consumer/instances` 返回可用实例。按目录返回的 `id`、成员名、来源和修订组装 `POST /api/v1/exec` 中的 `instance_ref`、`action`、`expected_source` 和适用的 `expected_revision`。MCP 使用单一 `/mcp` 入口。Worker 只读取可信的 `context.instance_ref` 和 `context.access_identity`。
- 已接入设备中，管理端 `plan_install` 可在请求创建实例时另选 `grant: true`。此决定留在 OIS，主机收到的是普通安装参数。仅显式批准的预览才能签发绑定设备、主体、包和操作的授权计划。只启动的实例可以登记，但不能凭登记或自报标签获得消费权。
- [实例与授权测试](../../../internal/ois/instance_test.go)核对两台设备同名应用、指定操作和独立撤销。另见[设备安装与授权](../../../internal/ois/device_operations_test.go)和[真实实例集成](../../../internal/integration/instances_test.go)。切换时应同时构建 OIS、OIC、SDK 与 Worker，旧授权和旧选择需重新核对。

### 从启动到一次执行

1. **准备。** 包声明本地 Action、Event、说明和契约。安装只准备产物。创建并启动实例时，OIC 核验包、实例身份、配置、目录或设备范围和实际就绪成员。嵌入 SDK 的宿主履行相同职责。Bundle 只负责交付与初始化。
2. **自动发布。** OIC 在受信通道登记真实实例。OIS 根据登记结果、提供者允许对外开放的成员及 Host 策略，自动发布它们的交集。项目专用实例首次登记即受资源范围约束，缺失绑定时不可用，不能先公开后收窄。无须 App 另行提交发布申请。运行中新增 Action 或撤回 Event 也按此更新。重复上报同一修订不重复建项，拒收迟到的旧登记。
3. **授权。** 每条权限明确主体、来源实例、允许的成员和资源范围。设备管理、安装、发布、发现、调用、上报和订阅分别核验。即使同一安装计划合并确认，也要能说明谁获准使用哪些操作。未授予的成员不对该消费者开放。受信的整实例策略只覆盖其明确允许的当前及未来成员，单项授权不会随升级扩大。禁止通过名称、模板、App 自报标签或同机关系补权。
4. **发现。** 以当前消费身份返回可见的 Host 和 App 实例、包标识、可用状态、可见成员及其契约、作用范围、预期来源与绑定修订。展示名和系统信息按权限提供。查询和翻页不扫描文件或启动应用，不合并不同凭据的授权。设备管理员可区分未启动、未登记、发布受限、无消费权及离线。普通消费者无权借诊断查询其他主体的实例。
5. **执行。** OIS 按本次受信身份解析确切成员，对照发现时的来源、修订、参数约束、委托和当前授权，再按 Ownership 找到持有通道的进程。OIC 复核实际实例及执行范围。仅交付该操作的业务参数。记录调用 ID、实际来源、成员、范围和修订以便沿原调用查回执。失效或多解时拒绝，结果未知不得自动重做。

### 如何固定来源

- 在逻辑 OIS 内，通道绑定预期 Host。目标由逻辑 OIS 身份、Host、通道、稳定的 App 实例身份、成员类型与本地名、资源范围共同限定。绑定修订标识本次核对的实际来源和约束。连接代次、worker 进程、包名、别名、网络地址都不足以代替它。
- 同一包的两个实例可以提供同名操作。同一通道重连到另一 OIS 副本时复核原记录，只改变有效连接归属。断线先停止派发，缓存只能显示上次状态。改名不换身份。删除重建必须得到新身份。换根、换实例、变更可用成员或权限时重验受影响绑定，收权不能等消费者刷新。
- 仅在一次任务中共同使用多个实例，由消费者选择。Workspace 维护有业务含义的项目与成员绑定，选择一个项目可访问其获准成员，调用直接到实际执行实例。App 组合出新的动作由实际 App 或 Code Mode 实现。App 的依赖引用只定位目标，跨 App 调用须另有授权。不能引入没有运行实现、只保存成员表的组合 App 或可授权 Env。

### 独立消费者与订阅

| 入口 | 无需 RA 的行为 |
| --- | --- |
| MCP | 客户端连接 OIS 的统一 MCP 入口。按已认证主体动态生成工具目录。两个获准来源有相同操作时，提供可区分的目标并要求明确选择。调用复核相同来源，不维护按 Service 命名的端点。 |
| HTTP、Core 原生命令、SDK | 通过同一受权目录选择实例成员，以固定来源、作用范围和预期修订调用。各协议可用不透明引用表达这些信息，引用本身不授予权限。 |
| Event、Subscription | 发布端核验实例与事件类型，订阅保存实际事件来源、消费身份、目的端与修订。投递前复核订阅权，若触发另一 Action 还须验证目标执行权。撤权停止后续投递，旧游标不能跨来源恢复。 |
| Code Mode | 临时子调用沿用调用者批准的逐项绑定，程序版本自行保存的依赖也须逐项授权。发布程序时只登记本实例新增的 Action。就近派发与跨机调用遵守同一限制。 |

例如同一 MCP 入口下，开发者只能读 Windows 的 Loom 项目及 Linux 的运行日志，运维者另可重启 Linux 指定实例。两人的可见操作由各自授权计算。无需创建名为 workbench 的对象，也不依赖 RA 的 Env。

### 一次性切换

盘点旧发布、消费身份、成员来源、资源范围、订阅、程序依赖、审批与客户端选择。仅迁移能逐项证明身份、绑定及权限等价的条目。旧入口的独立语义若无法用实例权限表达，停用并列出待重配项，不能按同名合并或默认扩大访问。排空或明确结束旧请求，保留原回执供审计。消费端与 OIS 一起切换，移除旧接口、清单字段、调用参数和回退路径。存量核查不构成运行时双读。

---

<a id="service-baseline"></a>

## 切换前的历史记录 · Service 发布与调用

以下各节仅解释切换前的实现、测试和部署格式，包含旧 vMCP 迁移行为。不能据此在目标协议保留 Service。

Service 是 OIS 的发布和访问单位。Action 可经 REST、可选 MCP 或授权原生调用，事件订阅见[成员类型](#event-members)。可运行的 Host A 示例把三个 App 的六个 Action 发布到一个 workbench。[部署指南](../../guides/service-files.md) · [完整 OIS 接口](ois-api.md)

[内置工作区发布及旧版按 Host 聚合](ra-workspaces.md#legacy)仅供存量核查。新项目支持应用声明成员后由 OIC 代申请，也支持管理实例动态申请托管发布。已有普通 Service、固定来源和旧客户端继续可用。

<a id="managed-publication"></a>

## 托管发布与 Metadata

[托管发布实现](../../../internal/ois/publications.go)与[多项目集成用例](../../../internal/integration/managed_workspace_test.go)提供核对入口。 普通 Service 由获授权的调用方维护。托管 Service 由获准的 App 实例申请并维护，静态声明可交由 OIC 代表该实例办理。OIS 共用同一份发布目录，记录管理主体、稳定发布标识、允许的成员来源、访问策略和绑定修订。托管权决定谁能改定义，和 Core 选取当前连接持有进程的 Ownership 分开。

1. **声明。** App 可在清单中声明可选 `metadata`，实例登记和 Service 发布分别携带适用于自身的元数据。`metadata.capabilities` 是带版本的契约标识列表。提供方说明操作、参数、结果与语义，识别该版本的消费者核对实际暴露的成员。组合 Service 可以只暴露一部分成员，不能自动合并所有源包的能力声明。
2. **申请。** OIC 按下述静态声明代申请，或转交管理实例提出的成员、对外名称和用途。OIC 核实发起实例、管理主体及可代管范围。OIS 按发布授权、固定来源、实例身份和有效登记验证申请。用户指定某个 Host 的后续新增范围时，授权绑定受信发布主体与允许的资源范围，不能靠自报标签纳入授权。
3. **维护。** 只允许原管理主体按适用修订更新或撤回。重连重报同一版本不重复创建，重名或换主体时拒绝接管。普通管理接口不能修改托管对象。断线保留定义，撤销或失效的绑定停止派发，不能按同名或同目录自动替换。
4. **消费。** OIS 只向获权用户返回允许公开的元数据与真实绑定。元数据不承载凭据，不替代来源、访问规则、就绪状态或管理权。OIC、OIS 核心无需内置能力名、业务字段或 Action 白名单。未知声明不妨碍使用其他获准的普通成员。必须识别某契约才能执行的操作，在声明冲突、版本未知或成员不符时暂停并说明原因。

普通 Service 可把同一 App 的查询、调用和修改能力分开发布。管理权限取决于受信调用身份、授权的成员和可操作的资源范围。名称、模板或已获准使用的其他 Service 均不赋予管理权限。提供方还要核实具体业务目标，见 [RA 对外管理示例](remote-agent.md)。

例如两个包都可声明 `loom.filesystem.v1`，实现可以不同。应用在项目 A 和 B 上启动的两个同版本实例不能互换。由 [Workspace 管理实例](ra-workspaces.md)申请管理和项目执行入口，RA 插件结合受信来源识别 `loom.workspace.manager.v1` 与 `loom.workspace.v1`。用途互斥属于这份应用契约。另见[安装与运行](packages.md)。

<a id="service-declaration"></a>

### 应用声明与自动发布

普通包可在清单根部声明一份期望发布的 Service。下例是 [Browser 联验](packages.md#browser)新增的片段。

```yaml
service:
  name: browser
  actions: [create_session, open_tab]
```

- `name` 是申请的对外名称，`actions` 显式列出本实例的本地 Action 名。不得指定其他实例、调用身份、凭据或宿主管理权限。缺项、重名、未登记成员须报告，遗漏列表不代表开放全部。清单和消费端别名都不能充当受信的 Service ID 或实际来源。
- OIC 先核定本机实例、成员和通道，获准后代表该实例向指定逻辑 OIS 申请。OIS 按申请与实际登记、发布许可的交集托管，按消费主体核验可见和可调范围。默认私有。只有预授权或有权者确认覆盖的主体和成员才可自动授予。安装计划可一次列明全部操作，缺项保留待办，不用匿名访问兜底。
- 内置 `oic` 管理 App 的宿主声明可带 `auto_publish: true`，表示配对获准并完成登记后自动申请本机管理 Service。仅由受信宿主提供该选项，外部包不能自称内置或借开关取得权限。重连复用原托管记录。新增成员、换来源或超出原范围时重新核权，撤权立即阻断未获准的派发。
- [Workspace](ra-workspaces.md) 等按项目组合多个实例的管理者仍可动态提出托管申请。[动态登记](app-events.md#dynamic-actions)不自动扩大发布范围。旧包可继续省略 `service`，由获授权的调用方通过现有管理接口或 [`loom-oi`](../goals/service-management.md) 选择真实成员并维护普通 Service。

## 模型与执行

| 模型 | 职责 |
| --- | --- |
| Host、Channel | Host 承载 OIC 和本机 App。Channel 是 OIS 路由到相应 OIC 的固定通道。 |
| App、Action | OIC 加载 App 清单并托管 worker，向 OIS 登记 Action 及状态。App 的业务逻辑在对应 Host 上执行。 |
| Service | 一份可持久化的发布配置，包含成员、访问规则和协议发布选项。同一来源可被不同 Service 复用。 |
| Service 成员 | 以 Service 内唯一的发布名引用固定的 `(channel, app, action)`。同名来源可分别命名。MCP 将成员呈现为 Tool。 |

发布者选定来源后，Agent 以成员的发布名发起调用。OIS 检查访问规则、成员归属及来源可用性，再把请求路由到对应 OIC。OIC 与 worker 沿用已有的调用、回执和取消链路。Agent 可以依次调用不同 App。Service 的 `events` 独立声明事件成员及其固定来源。

### 运行时登记的成员

应用可按[协商后的动态登记](app-events.md#dynamic-actions)提供新的 Action。以 [Code Mode](code-mode.md#publication) 为例，保存程序只产生实例内的修订，`publish_program` 请求登记可用来源。OIS 依据已有或新配置的 Service 发布关系及授权决定谁能调用。对外成员沿用原固定来源，绑定同时核对程序修订。允许使用该成员不包含管理程序或执行任意代码的权限。

<a id="event-members"></a>

## Event 成员

每个 `events[]` 含 `source.channel`、`source.app`、`source.event` 和可选 `name`，省略 `name` 时使用源事件名。见[Service 结构](../../../internal/ois/binding.go)及[事件来源定义](../../../internal/ois/events.go)。完整替换时须核对并提交要保留的所有成员。

| 成员 | 固定来源 | 授权目录与使用方式 |
| --- | --- | --- |
| Action | 通道、实际 App 实例、Action 名 | 发现发布名与入参契约。按消费权限调用，可作为订阅的执行目标。 |
| Event | 通道、实际 App 实例、事件名 | 发现发布名与可见正文契约。按订阅范围取得事实，不生成可执行的 MCP Tool。 |

[标准接入协议](ois-access.md)让独立 OIC 和嵌入 OIC SDK 的服务使用同一来源模型。上表的通道关联获准宿主，应用实例可以在已有服务中直接登记。Action 来源继续使用 `channel / app / action`，不在成员上选择传输。通道管理在授权后依据目标登记交付。例见[消费工具并反向提供入口](ois-access.md#ra-entry)。

OIS 维护成员种类和固定来源。相同包的不同实例、同机不同通道、同名但不同部署的成员不可互换。App 的本地声明只说明具备什么能力。宿主登记真实实例，OIS 决定允许以哪个名称发布、谁可以订阅及可见字段。仅有 Action 调用权不自动获得 Event 读取权，反向也一样。原有只含 Action 的 Service 不用增加空事件列表。

[事件到 Action 的绑定](../architecture/host-events.md#action-binding)由 OIS 的订阅管理维护，引用两端已发布成员，可跨 Service。成员改绑、授权变化或映射失效时，旧订阅不能自动向新目标发送数据。发布关系不包含脚本、业务判断或收件人的网络地址。[App 端声明示例](app-events.md)

## API

| 接口 | 行为 |
| --- | --- |
| `GET /api/v1/hosts`、`GET /api/v1/hosts/{id}/apps`、`GET /api/v1/actions` | 复用 beta 的来源目录，供管理者选择已登记的 Action。 |
| `GET /api/v1/services` | 列出 Service。 |
| `GET`、`PUT`、`DELETE /api/v1/services/{id}` | 读取、创建或完整替换、删除发布配置。一次提交成员、固定来源、访问规则和 MCP 发布选项。 |
| `/mcp/{service_id}` | `tools/list` 与 `tools/call` 使用这个 Service 的成员和权限。原生图像结果沿用 beta 的 MCP 映射。 |
| `POST /api/v1/exec` | 以 `service`、Service 内的 `action` 发布名和对象类型的 `arguments` 执行调用，与 MCP 共享来源和访问范围。 |

`actions` 按发布顺序排列。省略 `name` 时使用来源的 Action 名，成员名必须在本 Service 内唯一。`source.channel` 必须事先配置。成员可以只指定来源，让 OIS 从 OIC 的登记信息取得描述和输入 Schema。来源尚未登记时仍可预配置成员，MCP 发现会用对象 Schema 占位，执行须等待来源可用。`publish.mcp` 默认为 `false`，REST 执行仍可用。仅发布 MCP 时管理视图才包含 `endpoint`。

消费端若需固定本次调用的来源，可在 `tools/call` 的 `params._meta["loom.expected_source"]` 携带已发现的 `{channel,app,action}`。OIS 在派发时将它与当前成员的固定来源一起核对。变更返回 `BINDING_CHANGED`，此时尚未向 OIC 发送调用。未指定该字段时按原有规则使用当前来源。

下面的 `PUT /api/v1/services/workbench` 示例把 A 的上传和 B 的取回发布到同一个入口。此处的 `host-a`、`host-b` 是部署方已配置的通道 ID。

```json
{
  "actions": [
    {"name": "put_from_a", "source": {"channel": "host-a", "app": "file-store", "action": "put_file"}},
    {"name": "get_on_b", "source": {"channel": "host-b", "app": "file-store", "action": "get_file"}}
  ],
  "access": {"credential_env": "WORKBENCH_TOKEN"},
  "publish": {"mcp": true}
}
```

这个 REST 请求将 Host A 的截图上传到指定存储路径。

```json
{"service": "workbench", "action": "put_from_a", "arguments": {"path": "captures/83.png", "store_path": "shots/host-a/83.png"}}
```

## beta 配置迁移

Service 接替 vMCP 的发布及访问范围。新管理流程直接保存成员和来源，迁移同时覆盖首次导入的 YAML 和已有实例的持久 JSON。

- 以原 vMCP ID 建立 Service，维持对应 MCP 入口及其访问规则。
- 按原成员关系展开全局 Tool，保留发布名、描述、消费侧输入 Schema 和固定来源。不同 Service 中复用同一来源的成员可以有各自的发布名。
- 保留可信调用身份与原有作用域。OIS 仍用 worker 协议中的 `context.vmcp_id` 传递 Service ID。`context.access_identity` 在匿名模式下为 `anonymous:<service_id>`，启用凭据后为 `consumer:<service_id>:<credential_env>`。[App 运行协议](app-runtime.md)
- 首次导入 YAML 或读取 v1 持久 JSON 时，OIS 将展开后的成员保存为 v2 状态。首次配置不能同时声明同 ID 的 `services` 和 `vmcps`。后续重启沿用已保存的定义。
- 本版保留 `/api/v1/tools`、`/api/v1/vmcps` 和对应详情、写入路由。仍由旧 vMCP 管理的 Service 随旧配置同步。对同 ID 执行原生 Service PUT 后，其成员由 `/api/v1/services/{id}` 独立管理，再通过旧接口 PUT 同名 vMCP 会返回 `409 RESOURCE_IN_USE`。
- `POST /api/v1/exec` 接受新 `service/action` 或旧 `vmcp/tool` 字段对，同一请求混用两对非空字段返回 `400 INVALID_REQUEST`。这组兼容入口在本版有效，后续移除日期尚未确定。
