# Service 发布与调用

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

每个 `events[]` 含 `source.channel`、`source.app`、`source.event` 和可选 `name`，省略 `name` 时使用源事件名。见[Service 结构](../../../internal/ois/service.go)及[事件来源定义](../../../internal/ois/events.go)。完整替换时须核对并提交要保留的所有成员。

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
