# OI 接入 Loom Core 的目标架构

**架构与验收边界。** OIS 定义统一接入协议，通过 Service 发布能力并核定使用范围。独立 OIC 和已有服务可以用同一个 OIC SDK 接入。Core 负责消息传递、路由和恢复。何时发布事实、怎样消费或调用其他能力由应用决定。

[目标与验收](../goals/host-events.md) · [Service 发布边界](../reference/service.md#event-members) · [OIApp v2 清单与运行契约](../reference/app-events.md)

## 从单次调用到双向协作

两图从左到右依次是 Agent 和其他客户端、OIS、包含 OIC 与 OIApp 的 Host。图中的应用仅用于说明数据流。

**早期调用路径，供对照。** RA 经 OIS 的 HTTP 目录与调用接口消费 Service，MCP 客户端可调用同一成员。OIS 按目标通道派发并关联结果。当时的图没有展示后来增加的设备主动调用、事件、订阅和已有服务的反向入口。

![改造前，Agent 经 HTTP 或 MCP 调用 OIS，OIS 将请求发往固定 Host，结果沿原调用返回](assets/host-events-before.svg)

**双向接入。** 左上和左下展示同一 RA 消费工具、提供入口两个方向。RA 内嵌 OIC SDK，复用进程中的 Core 直连 OIS 的 Redis。右侧的独立 OIC 通过 SDK 复用 WS/WSS，设备和 worker 无需连接 Redis。OIS 的多个实例可共同组成一个逻辑端点，无需单独部署 Core 或另装事件 Service。

![接入 Core 后的 Agent、OIS 与 Host。微信发布事实，Today Use 通过已有 Action 消费，规则 App 独立订阅](assets/host-events-after.svg)

[OIS 原生通信](../../../internal/ois/native.go)、[跨实例转交](../../../internal/ois/relay.go)、[事件与绑定](../../../internal/ois/events.go)和[订阅补投](../../../internal/ois/subscription_replay.go)各有实现。图中的微信、Today Use 与规则应用是联合验收示例。按[场景](../goals/host-events.md)单独验证真实应用和跨部署效果。调用身份从现行主体透传转到[统一契约](../reference/ois-access.md#actor-identity)仍需实现。

本规范采用 [Loom Core](https://github.com/wyw-ai/loom-core) 的统一事件协议与路由契约（`docs/spec/protocol.md` 和 `docs/spec/routing.md`）。消息语义、订阅进度、归属代次和重投规则由 Core 定义。通道、实例、Service 和执行身份由 OI 解释。项目与能力契约由提供方和使用方解释。两侧各自部署，跨部署信封携带获准的正文或可读取的引用，不能只传对端私库中的事件 ID。

<a id="access"></a>

## OIS 与两种宿主怎样连接

同一套接入语义覆盖登记、发布、双向调用、事件与订阅。下图展开宿主内部的边界，双向线表示两侧都能发起请求和交回结果。

```mermaid
flowchart TB
    subgraph Embedded["已有服务 · 以 RA 为例"]
        RA["业务处理函数与工具调用"] <--> SDK1["内嵌 OIC SDK"]
        SDK1 <--> RC["宿主已有 Core"]
    end
    subgraph Device["设备 · 独立 OIC"]
        App["本机 App worker"] <-->|JSON Lines| Local["清单、实例与进程管理"]
        Local <--> SDK2["OIC SDK"]
    end
    RC <-->|命令、事实、回执| Redis[("目标 OIS 的 Redis Streams")]
    subgraph Server["OIS"]
        Core["内嵌 Core"] <--> Access["标准接入与通道管理"]
        WS["WS 连接持有者"] <--> Access
        Access <--> Registry["登记与 Service 发布"]
        Access <--> Tasks["调用与订阅管理"]
        Registry -->|固定来源与授权| Tasks
    end
    Redis <--> Core
    SDK2 <-->|WS / WSS| WS
```

SDK 只实现宿主接入职责。独立 OIC 在其上托管本机 worker，RA 则把处理函数绑定到自己的投递机制。第三方服务也可直接实现协议。详见[标准接入、生命周期和路由](../reference/ois-access.md)。

## 模块与状态

| 模块 | 负责的决定和记录 |
| --- | --- |
| 协议接入 | HTTP API 和 MCP 保持原有发现、调用、结果及错误格式。SSE 向外部客户端推送获准内容。宿主使用标准接入协议，WS/WSS 与 Core 传输共用登记、授权和调用语义。 |
| 资源与目录 | 维护逻辑 OIS 身份、授权、通道与预期 Host、有效登记、App 实例及 Service 的管理主体和发布绑定。目录展示获准的元数据、Action 与 Event 成员，保留固定来源和适用修订。 |
| 调用管理 | 核实调用主体和目标成员，冻结调用身份、来源、结果格式、执行尝试、期限与回程。关联受理、派发、取消、核对与终态。 |
| 事件与订阅管理 | OIS 解释发布和消费权限、成员选择、正文可见范围及投递目标。内嵌 Core 提供事实分发、定向命令、回执关联、独立进度和恢复。 |
| 通道管理 | 维护逻辑通道与获准宿主的绑定，核验登记、事实、请求和执行结果。向固定目标交付。使用独占连接时，登记、续期并在交接时隔离旧代次。 |
| 持久化 | 同一逻辑部署共享权威配置、授权、有效登记、绑定修订、订阅、请求、去重及待发记录。允许重建本地缓存。各进程仅在本机持有实际连接和等待对象。 |

<a id="storage"></a>

### 存储与本地事务

遵循 [Core 存储契约](https://github.com/wyw-ai/loom-core/blob/main/docs/spec/storage.md)。Core 独立使用时默认采用 SQLite。OIS 嵌入 Core 时注入宿主的 SQL 连接池和事务适配器。OIS 管理自己的业务表和迁移，Core 自行管理内部表和迁移。

- **部署边界。** 首版单机可用 SQLite，多实例使用 PostgreSQL。同一逻辑 OIS 的实例共用权威数据库和 Core 的 `namespace`，共享上表所列的业务状态及 Core 的收件、待发、订阅进度与资源归属。实例各有运行身份，物理 WS 连接只留在持有进程，接管时隔离旧代次。不同 `namespace` 的 Core 状态隔离。RA 与 OIS 即便共用数据库也各用自己的命名空间、业务状态和授权。
- **提交边界。** OIS 开启本地事务，将事务交给 Core 参与，再统一提交或回滚。例如 OIS 保存执行结果时，Core 在同一事务内登记待发回执。接收时，收件记录与业务处理结果或可恢复待办一起提交，之后才确认传输。RA 在本地独立提交，跨部署不共用事务。
- **传输边界。** Redis Streams 负责传输与调度。提交后再对外发送，物理 WS 写入与应用执行都在数据库事务外。进程内允许直接调用校验函数，无需逐层发送 Redis 消息。高频媒体走独立通路，事实可携带时间范围与获准读取的引用。Redis 键布局、具体 SDK 签名和帧名留给实现设计。

## 接入与运行

1. **启动与配对。** OIS 加载同一部署的发布配置和授权，注册 Core 处理器。配对确定通信域、逻辑端点与受限身份。HTTP 保留发现和配对能力。RA 通过 OIC SDK 复用本进程 Core，直连所选 OIS 的 Redis Streams，原生命令、回执和反向入口调用不经 HTTP POST 加 SSE 中转。未接入 Core 的客户端保留原有入口。
2. **宿主上线。** SDK 与 OIS 协商接入能力。独立 OIC 还与 worker 单独协商，嵌入式宿主直接注册处理函数。OIS 核验通道和宿主身份，收到有效登记后才将能力置为可用。登记包含实际 App 实例、Action、可发布的 Event、执行范围及适用的管理主体。未协商新能力时只走双方支持的旧协议。
3. **发现与授权。** OIS 依据登记与[托管发布规则](../reference/service.md#managed-publication)维护一份 Service 目录。RA 的工作区视图从中派生。一次配对、连接成功或知道资源键均不自动获得读事件、调用 Action、安装应用或管理工作区的权限。原生路径需满足对应的身份与传输保护要求，不得伪造 HTTP 鉴权上下文。
4. **收发。** `event` 表示已发生的事实，可匹配零到多个订阅。`command` 要求一个逻辑目标接手一次请求。`receipt` 只按原调用的可信反向路径返回。事实可以产生新的命令，二者分别保留身份和因果关系。普通订阅不能取得私有回执。

<a id="ownership"></a>

## 通道归属与多实例

**固定来源回答要用哪项能力，Subscription 回答哪个逻辑处理器要接手，Ownership 回答哪个实例现在能动用这项资源。** 三者都不能代替授权。

- Action 的固定来源是 `(channel, app, action)`。事件来源按通道、实际发布实例与事件名核实。App 接收者由订阅目标决定。允许同一 Host 绑定多个 Channel，不能按主机名或 App 名猜测通道。
- 有独占资源的定向调用由 OIS 对外提供稳定资源键。以 `(office, ois-office, channel:windows)` 为例，前两项是通信域与逻辑端点，第三项由 OIS 解释。Core 只按键处理临时归属。OIS 持久 `instance_id` 标识部署，各进程另有独立运行身份。RA 适配器从获准的工具绑定取得键并带上预期来源和适用的工作区修订，模型无需选择进程或代次。
- 两个 OIS 实例可以注册相同订阅。普通消费组能分摊收件。发往独占连接的定向下发还要求持有匹配资源的有效代次。缺键、错绑或无法确认归属时禁止派发。不得让所有 Host 先收全量消息再丢弃，也不需要给每条连接手工配置路由。
- WS 连接可用后取得通道归属，断线释放，崩溃后到期回收。接管须使用更高代次。续租、释放、登记更新、投递确认与执行准入都核验当前实例和代次。若旧连接可能继续发送，须在最终接收处隔离旧代次，或先保证旧连接失效。
- 向已登记的 Core 逻辑端点交付时，OIS 仍核对通道和成员。若同一端点的合格副本共享处理状态且没有独占资源，可在同一订阅内竞争收件。详见[路由条件](../reference/ois-access.md#routing)。
- OIS-A 回答目录查询时应看到 B 或 C 的有效登记。托管发布、撤权与改绑依据部署级状态。项目定义留在 Host 的管理 App。同一绑定从 B 切到 C 不改变工作区身份、工具来源或订阅位置。若实际实例、执行范围或成员契约被替换，按原绑定和修订复核，不能静默换目标。

[Server](../../../internal/ois/server.go) 在实例内持有真实连接和等待记录。[跨实例转交](../../../internal/ois/relay.go)负责将调用交给持有者。多副本验收还须核对[工作区发布](../../../internal/ois/workspace_publication.go)、目录可见性、HTTP 分页游标、配对请求、MCP 会话与故障接管，不能从一次转交成功推断所有状态都能跨实例接续。

### RA 读取 Windows 文件

RA 在本地事务中保存 ToolCall 与待发命令，向 `ois-office` 提交 `request_id`、固定工具绑定、资源键和参数。OIS 按可信调用身份、授权与绑定校验。通道管理可直接注册为定向命令处理器，只有持有者能向该 OIC 发出 `invoke`。结果经实际执行连接和 `call_id` 核实，OIS 一起保存执行结果和待发回执。RA 按请求归回原 ToolCall，由 RA 决定 Run 续跑。

Windows OIC 从 B 重连到 C 后，B 释放或失效，C 重新登记并取得下一代归属。同一 Session 的下一次读取沿用原目录绑定，分配新请求 ID。迟到的旧结果只能核对旧请求。旧请求恢复规则见下文。跨部署调用方和 OIS 分别持有自己的数据，无需读取对端私有事件库。

<a id="action-binding"></a>

## 一条订阅直接调用已有 Action

一份授权订阅可以把已发布的事件绑定到已发布的 Action。由 OIS 管理这份绑定，并代指定的消费身份发起普通调用。目标 App 不需订阅、接收事件帧、接入 SDK 或修改清单。下面是启用 Core 的 OIS 配置片段。须事先发布来源和目标，并让环境变量 `OI_EVENT_BINDING_TOKEN` 引用的身份同时获得两侧授权。见[绑定校验](../../../internal/ois/events.go)与[跨主机测试](../../../internal/integration/events_test.go)。

```yaml
subscriptions:
  wechat-to-today:
    source: {service: wechat, event: message_received}
    target: {service: today-use, action: record_message}
    credential_env: OI_EVENT_BINDING_TOKEN
```

示例中获准的正文为 `{"sender":"alice","content":"测试消息 817"}`。如果已有 Action 就接收这两个字段，原样传入正文。假设目标改用 `text` 接收内容，可在绑定上声明 `input_mapping: {sender: sender, text: content}`，左边是目标参数，右边是正文中的来源字段。目标只收到映射选出的值。这一步生成 Service 调用参数，和 OIC 按目标 App 清单进行的本地参数适配分开。不得传入整份事件信封、私有上下文或调用凭据。

```mermaid
sequenceDiagram
    participant W as 微信 OIApp
    participant A as Host A 的 OIC
    participant S as OIS 与内嵌 Core
    participant B as Host B 的 OIC
    participant T as 原版 Today Use
    W->>A: 上报 message_received 和稳定来源标识
    A->>S: WS/WSS 传递来源实例与事实
    S->>S: 核实登记和发布权限，提交事实
    S-->>A: 确认已收件
    S->>S: 匹配订阅，按获准正文准备调用
    S->>S: 登记唯一请求，复核双方权限和固定目标
    S->>B: 当前持有者下发原协议 invoke
    B->>T: 调用已有 record_message
    T-->>B: result 或 error
    B-->>S: 原连接和 call_id 返回结果
    S->>S: 保存本订阅的调用结果与处理位置
```

1. **谁能建立。** OIS 在建立绑定时核验操作者的管理范围，并保存可核实的执行主体、授权依据、源及目标成员、映射、修订和生效位置。执行主体必须同时有权读取来源事件并调用目标 Action。发布者身份、管理者凭据和事件正文不得自动成为执行身份。
2. **谁来匹配。** 微信只报告自身事实。OIS 按受信通道和实际实例校验发布范围，重传同一次上报应认回同一事实。Core 按逻辑订阅独立分发。源端收件确认不表示目标已完成，接收者不存在时事实仍可成立。
3. **怎样产生参数。** 先按授权裁剪，兼容时直接用正文，否则限于明确的顶层取值、选择和改名。配置时检查已知冲突，消费时检查实际字段及可适配性。缺少必填值或类型不兼容时记录失败，禁止派发。正常调用仍走 OIC 的现有参数适配。脚本、条件分支、模型推理和多步编排交给独立 App。
4. **怎样避免重复。** 在部署范围内按 `(订阅 ID, event_ref)` 登记一次消费，原子保存命中的修订、参数、固定目标、稳定请求 ID 与可靠待办，再确认该次传输。换进程、传输重投或修改修订不能重建同一请求。两个独立订阅分别处理，同文不同事实也分别处理。
5. **如何派发。** 通过正常 Service 调用路径重新检查订阅状态、来源可见范围、目标调用权、实际来源与适用修订。已撤权、停用、来源换绑或超期均不得开始新动作。当前通道持有者只交付既有 `invoke`。无需向旧 Host 下发事件帧。
6. **如何收尾。** 回执仅完成该订阅派生的调用。分别记录事实收件位置、待办和执行结论，结果可按事实 ID、订阅 ID、请求 ID、调用 ID 查询。只有目标确认成功才标记执行成功。失败或未知不能阻断其他订阅，也不把结果广播给原事件订阅者。

[微信与 Today Use 的验收步骤](../goals/host-events.md#wechat-today-use)用实际目录中的已有成员核验此路径。

## App 主动订阅与主动调用

支持扩展协议的 App 可以在运行中经 OIC 建立、修改、取消订阅。OIC 从真实 worker 关联本机实例与执行范围。OIS 核权后绑定接收者，返回有效范围、修订与覆盖起点。收到事实时，接收方可以是原生 App、绑定到 Action 的处理器或获权的外部客户端，各自独立确认。订阅变更按来源位置交接，断线从已确认进度恢复，不可补读的范围明示缺口。取消一份订阅不影响其他接收者。

<a id="ra-management"></a>

### 同一个 RA 部署对外提供管理能力

RA 内嵌 OIC SDK，用一个稳定逻辑端点登记 [`remote-agent`](../reference/remote-agent.md) 的选定 Action。多个 Pod 共享处理状态，按同一逻辑订阅竞争接收。扩容不新增每 Pod 一份 Service。资源有独占要求时仍按[通道与归属](#ownership)核验。OIS 不维护 Agent 的身份、会话或权限表。

```mermaid
flowchart LR
    C["获授权的调用方"] -->|Service 成员与参数| S["OIS 核验身份、来源和绑定"]
    S -->|Core 定向命令| A["RA 内嵌 OIC SDK"]
    A -->|remote-agent| M["RA 管理 Action"]
    A -->|ra-home| F["受限文件视图"]
    R["当前 Run 的 loom.self"] --> V["RA 资源校验与应用"]
    W["WebUI 经 RA API"] --> V
    M -->|配置修改| V
    F -->|路径映射与字段差异| V
    V -->|定义、修订、变更记录| P[("RA PostgreSQL")]
```

上图只画修改定义的请求。RA 核验目标、可改字段与可委托范围，按资源修订一次提交，回执沿原调用返回。OIS 的绑定修订防止换来源，RA 的 `expected_revision` 防止覆盖业务资源，两者独立。即使发起方和提供方在同一部署，跨 Service 调用仍经 OIS 授权。Agent 内置自我管理直接由 RA 受理，断开 OIS 后仍可修改获准的自身字段。

RA 在自身事务内一并记录收件、业务结果或可恢复待办及 Core 待发回执。OIS 在自己的事务中保存调用和下游请求关联。稳定请求标识按可信主体和 Service 隔离，重投先核对原来源、目标、操作和参数。相同请求在另一副本只返回既有状态，不能因已成功提交使原修订变旧而重新应用。异参复用被拒绝。结果不明时[核对原调用](../reference/ois-access.md)，不经另一入口盲目重试。

### 规则应用调用已发布的 Agent 入口

规则引擎作为普通 OIApp 独立订阅微信事实，按应用自己的规则判断。命中后使用已发布的 `one.call_agent`。对 OIS 而言，这是一次普通 Service 调用。下图与[同一宿主的双向绑定示例](../reference/ois-access.md#ra-entry)使用相同来源。

同一条链路也能处理官方 Chat OIApp 经 OIC 发布的观察。目标 [规则引擎](../reference/rule-engine.md)可在命中前按普通 Service 调用已发布的 Code Mode 程序，收回判断，再由引擎核权并提交意图。已知身份和引用可直接核实。需要取证或判断的程序按[固定依赖和预算](../reference/rule-engine.md#evidence)调用 `media-use`、`model-use`。Chat 的公开 RPC 通知到 Chat App 为止，OIS 不读 Chat 的私有事件库。已由直接收件路径负责的消息不再从规则自动交办。[等 Hansion 回复接口设计](../goals/host-events.md#hansion-reply)

```mermaid
sequenceDiagram
    participant W as 规则 OIApp
    participant B as 独立 OIC
    participant S as OIS
    participant X as OIS Redis
    participant A as RA 内的 Core 与 OIC SDK
    participant R as RA 入口
    R->>A: 注册固定目标的 remote-agent.call_agent
    A->>X: 登记能力与修订
    X->>S: 核实 ra-main 绑定的端点 ra-a
    S->>S: 按发布规则关联 one.call_agent
    S-->>X: 返回登记结果
    X-->>A: 确认有效登记
    W->>B: 调用 one.call_agent（content、可选 occasion_key）
    B->>S: WS 上报调用及可信来源
    S->>S: 核权并保存原调用与目标绑定
    S->>X: 向 ra-a 发出命令
    X->>A: 合格副本接手
    A->>R: 交给已登记的处理函数
    R->>R: 核权、去重并持久保存 Delivery
    R-->>A: 已可靠收件
    A-->>X: 原请求的回执
    X-->>S: 关联原调用
    S-->>B: WS 回执
    B-->>W: 入口已收件
```

OIS 持久保存发起方、请求映射和因果引用。RA 核对可信来源、稳定意图和预绑定目标，自行选择 Session。回执表示该入口已可靠收件。Run 完成和结果交付另有约定，OIS 无需理解规则条件或会话语义。

**跨 Host 待联验。** 现行[主动调用](../../../internal/ois/active_consumer.go)的请求范围包含具体实例和服务凭据。目标要求可信上下文另带 [`decision_id`、`purpose_ref` 与 `source_ref`](../reference/rule-engine.md#handoff)，保留原身份校验，按有效交接核对同一决定。单个请求防重不能证明跨 Host 只交付一次。

### App 调用另一台主机上的 OCR

假设 Host A 的规则 OIApp 收到一张图，需要 Host B 上的 OCR。图中表示职责之间的数据流，内部步骤可以在同一进程完成。

假设 Service `vision` 发布了 `media-use` 的 `read_ocr`。在已授权的应用端，一次调用可写作 `await oi.call("vision", "read_ocr", {image: image_ref, request_id})`。SDK 将请求交给本机 OIC。使用 Code Mode 时通过绑定好的工具名调用同一成员，无需让规则作者自行建立 WS 连接、订阅回执或配对 ID。

```mermaid
sequenceDiagram
    autonumber
    participant A as Host A · 规则 OIApp
    participant CA as Host A · OIC
    participant I as OIS · OIC 接入与通道管理
    participant E as OIS 内嵌 Core
    participant S as OIS · Service 调用处理
    participant CB as Host B · OIC
    participant B as Host B · media-use
    A->>CA: 本机请求 r，调用 vision 服务的 read_ocr 成员
    CA->>I: 沿 A 的 WS/WSS 上报请求与来源实例
    I->>E: 核对通道绑定后发布来自 A 的调用请求
    E->>S: 交给调用处理
    S->>S: 校验授权和固定绑定，关联 r 与 call_id
    S->>E: 发布定向命令，目标为 B 的已绑定成员
    E->>I: B 的通道消费自己的命令
    I->>CB: 沿 B 的 WS/WSS 下发 invoke
    CB->>B: 在固定的本机实例上执行
    B-->>CB: 返回结果或执行错误
    CB-->>I: 沿 B 的原连接上报回执和 call_id
    I->>E: 发布带有可信连接来源的回执
    E->>S: 交给原调用，核对 call_id 和预期执行方
    S->>E: 为 A 的原调用实例生成定向回执
    E-->>I: A 的通道消费自己的回执
    I-->>CA: 沿 A 的 WS/WSS 返回
    CA-->>A: 完成本机请求 r
```

| 参与方 | 决定或保存什么 |
| --- | --- |
| 发起 App | 根据业务需要选择公开 Service 成员。部署时可以绑定 Service 标识，业务代码无需知道对端 IP、Host、通道或私有 handler |
| 来源 OIC | 从实际 worker 连接识别本机实例及执行范围，把请求交给 OIS，并保存本机请求与发起实例的关联。App 自报的身份不能覆盖宿主识别结果 |
| OIS | 将来源关联到获准的消费身份，校验 Service、实例及访问范围，按成员的固定 `channel / app / action` 决定目的地。为每次调用分配独立 `call_id`，记录可信发起方及预期执行连接 |
| 目标 OIC 与 App | OIC 按已发布绑定选择本机 worker，交付参数。目标 App 完成业务动作并沿原调用返回结果 |

若 OCR 也在 Host A，[当前 OIC](../../../internal/oic/active.go) 仍把普通 Service 请求送到 OIS。下述优化保留 OIS 校验和目标绑定。若 A 在处理另一条 Action 时发起调用，子调用有自己的 ID，父调用 ID 只用于关联追踪。它不会授予父调用方、Host 或管理员的权限。事件触发的调用也不要求有父调用。

<a id="local-routing"></a>

### OIS 决定能访问谁，OIC 选择怎样抵达

App 只认识获准的 Service 和成员。OIS 从受信的调用身份、发起实例、发布绑定和当前权限确定唯一目标。Core Ownership 只定位持有目标通道的 OIS。OIC 可以缩短这一次传输，不能搜索替代成员、改变消费身份或自行扩权。普通请求可以使用短期本机权限。持续操作支持同一部署中由同一或不同 OIS 实例持有的连接。[分副本实测](../../reports/execution-placement-20261216.md)覆盖本机多通道和模拟表面，跨物理机仍待验证。[宿主协商](../reference/app-events.md#transport) · [授权与失效](../reference/ois-access.md#execution-grant)

| 实际位置 | 请求、数据和结果怎样走 |
| --- | --- |
| A 上的 Code Mode 和 computer-use 由同一 OIC 托管 | OIC-A 向 OIS 核准绑定。允许复用时，后续匹配请求由 Code Mode → OIC-A → computer-use，回执沿原路返回。两个 worker 仍用原协议。若双方支持连续观察，OIC-A 可另行协商本机缓冲区，接收方只读获准片段。 |
| Code Mode 在 A，computer-use 在 B | 普通请求由 OIC-A → OIS → 持有 B 通道的 OIS → OIC-B 交给目标，回执按原绑定返回。两通道同属一个 OIS 实例时省去实例转交。持续执行时 B 向 A 交付获准观察，A 向 B 发送有时限的建议，B 核验后才操作并返回实际回执。 |
| A 发起，指定 B 上的 Code Mode 执行 | B 已有可用执行实例、获准取得指定修订且依赖齐备时，发起方才可选择这一路径。OIS 对 B 上的实例重新核权。执行和设备都在 B，A 只接收获准结果。记录实际执行位置，不能把这次计作 A 上程序跨机控制 B。 |

**同机判据。** 首期要求同一受信 OIC 能同时验证两个在线实例、同一有效通道、工作区范围和各自进程代次。还须命中 OIS 允许本机执行的有效授权。相同主机名、IP、容器宿主或 App 名均不足以证明。不能本地满足逐次批准、原调用方回调、全局去重或同步审计时，派发前沿用 OIS 路径。授权无效时先拒绝或重新核权。

**只派发一次。** OIC 在本机交付前按 OIS 认可的调用标识范围登记逻辑请求、实际来源和去向、修订、预算与反向路径。可复用授权须有唯一负责该请求去重的宿主，重复或换路请求先查原登记。结果、取消、超时、同键异参和未知结果遵守[普通回执契约](../reference/ois-access.md)。一旦可能交付，不能超时后再经 OIS 执行一次。已发布事件仍由 OIS 接收、按订阅投递和确认。

**跨机连续数据。** 建立操作、核权、续期、变更和停止沿 OI 控制路径。两端宿主按批准的方向、接收者、数据种类和带宽协商独立传输，可选受保护的直连或获准中继。端点只接受当前操作的对端。帧、音频块和高频反馈无需逐个写入 Redis 或挤占控制连接。若只允许特征离机，就在 B 提取后发送。未授权、无可用路径、时钟误差过大或延迟超过有效期时，不启动或停止相应控制，单独获准的只读观察仍可用。禁止静默搬运程序、改发原画或换一个目标。

下图以同一 OIS 部署内的跨机执行为例，省略了实例之间的转交。两个 App 在同一 OIC 时，中间的观察与建议在本机传递，授权、撤回和查证仍然适用。

```mermaid
sequenceDiagram
    participant C as Code Mode
    participant A as OIC A
    participant S as OIS
    participant B as OIC B
    participant D as computer-use
    A->>S: 请求执行固定程序并使用已发布的设备成员
    S-->>A: 执行范围、目标、期限和接收限制
    S-->>B: 允许的执行实例、观察范围和输入限制
    B->>D: 绑定操作、视野和控制代次
    D-->>B: 设备就绪
    B-->>A: 确认设备就绪和数据路径
    par 现场交互
        loop 两端授权和现场条件都有效
            D-->>B: 新观察、帧号和有效期
            B-->>A: 获准外发的区域或特征
            A-->>C: 交付本轮观察
            C->>A: 有时限的建议
            A->>B: 原操作、意图修订、步骤和依据
            B->>D: 交设备复核并决定是否执行
            D-->>B: 实际输入及释放状态
            B-->>A: 当步反馈
            A-->>C: 用于下一轮判断
        end
    and 独立停止
        alt 停止或撤权可达
            S->>A: 停止程序提出新建议
            S->>B: 独立通知原设备
            B->>D: 禁止新输入并释放
        else 控制失联或本地到期
            D-->>D: 自行停止并释放
        end
    and 异步报告
        A-->>S: 运行进度和判断摘要
        B-->>S: 已核实的操作结果、释放与缺口
    end
```

<a id="async-report"></a>

### 怎样在不等待上报的情况下保留执行依据

1. **先保证停手。** 控制方在设备侧维护有效代次、最后输入和释放状态。停止、撤权和本地超时独立于脚本、模型、媒体和上报队列。共享连接时限制单次写入量并为控制留出容量。若已有阻塞写无法抢占，设备仍须自己到期释放。
2. **区分可合并和必须查证的记录。** 高频观测用有界缓冲，连续帧可取最新，瞬时提示保留短片或标明漏采。延迟、丢帧、队列深度按窗口汇总。受理、授权变化、关键输入的序号及结果、失败、停止、释放和最终状态留在可恢复的本机记录中。先有足以核对的登记，再允许有副作用的步骤。记录空间不足时停止新增风险操作，优先释放，缺失的证据标为未知。
3. **异步送达。** 执行端和设备各自按原操作、来源实例及代次、单调序号记录产生时刻、覆盖区间与缺口。OIC 从本机待发送记录分批上报。OIS 按来源去重，持久接收后确认，发送端再回收已确认的待发副本。丢确认重发同一记录，同键异文报冲突，乱序不能越过缺口确认整段。断线恢复先核实接收范围，迟到记录只补原历史，不覆盖新控制。
4. **按用途分发。** 私有进度和回执只回原授权接收者。另行声明和获准发布的事实才走 [App 事件](../reference/app-events.md)，重试沿用相同事件 ID。OIS 收件、订阅者处理、设备已释放分别取证。原始音画默认留在采集范围内，按需交付有期限的证据引用，读取时再核权。上报不自动写入记忆。

[Code Mode 持续程序](../reference/code-mode.md#continuous-program) · [同机与跨机联验](../goals/host-events.md#placement-trial)

### 组合调用与程序发布

官方 [`code-mode` OIApp](../reference/code-mode.md) 在 Host 侧执行代码。临时组合由原调用者限定工具范围，子请求经 OIC 送入 OIS，按[受限委托](../reference/ois-access.md#delegation)在本域派发或交回原宿主。已发布程序调用固定依赖时，可按[授权路径](#local-routing)在本机交付。应用管理版本和依赖，OIC 负责登记可执行的修订，OIS 仍按普通 Service 成员发布。[发布时序图](../reference/code-mode.md#publication)展示从保存到另一位调用者取得结果的全过程。

**端侧协作目标。** [持续程序](../reference/code-mode.md#continuous-program)由获准的 Code Mode 实例调度固定修订。优先靠近设备运行，也可按[跨机范围](#local-routing)执行。观察程序读局部证据，操作程序提出下一步，设备控制方负责核权、实际输出和释放。规则引擎可根据已发布的变化提醒承办者，无需逐帧调度或接管键鼠。

<a id="bounded-control"></a>

### 设备怎样执行和停止一段连续动作

**适用范围。** 下述目标只约束声称能连续操作、可中止的应用。使用普通 Service 成员和回执即可。Core 按归属路由，OIS 核对固定成员和授权，OIC 把请求交给目标实例。画面、声音和高频控制留在获准的端侧或媒体连接。事件可传观察与覆盖、状态变化或效果引用。模型的预测与临时状态由使用方解释，无需在 OIS 注册模型类型或向量格式。

**观察与控制分别授权。** 多个参与者可以各自读取允许的窗口、音轨和时段。转交片段引用不会扩大读取范围，也不转交输入权。采集可以跨多次调用持续，调用者按需取新观察并登记下一步。只有实际发布的事件才能用于订阅，获准读取画面不代表每一帧都会产生事件。暂停某次输入不关闭其他获准的观察。若当前输入依赖的观察已失效，执行端先停下依赖它的动作。

1. **发出前能定位。** 调用方在首次发送前保存应用操作号和观察依据，绑定可信控制主体、原设备与实例、目标、控制版本、范围及截止条件。调用链区分应用操作号和每次传输的 `call_id`。同一操作重投不能重复执行或延长期限。控制参数、停止与结果读取各按实际成员及当前授权检查。执行者与有权叫停者可不同。两次请求分别携带可核实的原操作绑定，按[受信调用身份](../reference/ois-access.md#actor-identity)核验实际主体和委托，不以叫停者替换原控制主体。停止先到也能验明作用范围。仅有操作号不能取得权限。
2. **设备端把关。** App 验证当前控制归属、观察是否仍适用、允许动作和剩余期限。模型可以直接提出动作，必须与程序生成的动作经过同一执行检查。控制进程在每次发出输入前核对当前有效版本，不能将一整串不受控制的输入提前交给设备。失焦、授权失效、断连或本地期限到达应在端侧停止并释放，不能依赖云端再发一条消息。
3. **停止能抵达。** 应用需要停止时由有权的控制方经原实例的停止能力指定原操作。可采用短请求受理、本地执行、按原号查结果的方式。也可并行处理停止，收包、调度和执行均不得等被停动作自然结束才处理停止。停止与输入提交在同一资源上有确定的先后顺序。停止先到时，核准原范围后阻止同号迟到操作，直到其确定不能再生效。旧控制失效后重连不得自动续做。做不到这些的实例只提供能可靠结束的有限动作。
4. **回执证明到哪一步。** [调用层取消](../reference/ois-api.md)只涉及指定请求。[OIC worker](../../../internal/oic/worker.go) 等不到取消确认时可返回 `CALL_RESULT_UNKNOWN`。终止等待、已送达停止、已释放输入、外部系统已经生效分别核实。已发出的动作不能靠取消回滚。回执丢失时按原操作补查和重新观察，不能证明的结果维持未知。

**交办改变时怎样换手。** 上层解释自然语言，决定哪些操作失去依据，先禁止按旧决定发出新操作，再按原号停止可能在途的操作。普通建议或获准查看进度都不会改变控制权。调用方分别记录改口与设备停手时刻，按回执核对期间仍可能发出的输入。OIS 无需解析交办内容或指定承办 Session。

通用键鼠、专用 App 和程序若共用同一组输入，须在设备端共用控制归属和有效代次。不能协调的入口不得同时启用。接手前须确认旧控制不能再发输入、原先持有的输入已释放，再核实当前授权并取得新观察。旧代次的请求换操作号、换 Service 别名或经程序转发仍然无效。用户直接接管时先阻止自动输入，交还时也要重新核实。

具体字段和控制范围见[通用键鼠](https://github.com/wyw-ai/loom-oi-apps/blob/main/docs/spec/reference/computer-use.md#input-step)、[可选游戏操作](https://github.com/wyw-ai/loom-one/blob/main/docs/architecture/tool-catalog.md#game-control)和 [scene-use 的角色动作](https://github.com/wyw-ai/3d-scene-use/blob/main/docs/spec/reference/capabilities.md#actions)。

## 故障与兼容边界

- **尚未派发。** 能证明未送出时可按契约明确报告不可用，或在原请求期限内等待下一持有者并再次核权。已过期且未派发的命令必须拒绝。
- **可能已派发。** 失联、取消超时或回执丢失时先核对原执行。已保存结果可以补回执。无法确认时保留 `unknown`，不能自动重做。旧 worker 不具备执行对账时，Core 的收件去重无法保证外部动作恰好一次。
- **身份隔离。** 同一 App 的不同工作区、逻辑实例和 worker 启动代次分别核实。重连后只向可验证的原请求交付结果，不靠复用本地编号完成另一调用。插件、App 和模型无需获得 Redis 凭据。
- **嵌套调用不能占住收包循环。** 发起 App 的业务处理可以等待 OCR，但 worker 或其 SDK 必须继续从 stdin 读取并分派回执，OIC 也必须继续读取 worker 和 WS。若子调用需要的串行 worker 或并发槽已被父调用占住，应明确报告繁忙或在期限内结束等待。OIS 调用处理负责关联与超时，通道管理继续收发其他消息。
- **混合版本。** 原有 `start/ready`、`invoke/result/error/cancel` 和结果格式继续适用。动态订阅、新事件帧和 App 发起的请求需要两段都支持，详见[清单与运行契约](../reference/app-events.md)。
