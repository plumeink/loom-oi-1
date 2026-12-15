# OIApp v2 事件扩展

本文区分[已实现的运行时订阅协议](#worker-delivery)与下文的扩展设计。原有 Action 见 [v1 清单和 worker 协议](app-runtime.md)。

## 什么时候需要改 App

| 需要的行为 | 应用作者和部署者各做什么 |
| --- | --- |
| 继续提供已有 Action | 直接保留 v1 包。升级 OIS 或 OIC 不要求改清单、代码、SDK 或握手。 |
| 让宿主代申请静态 Action 的发布 | 新清单可提供 [`service` 声明](service.md#service-declaration)。无需为此实现事件协议或动态登记。既有包继续由获授权的调用方发布。 |
| 一条事件到了就调用已有 Action | 部署者将获准的订阅绑定到已发布的 Service 成员，必要时配置输入映射。只要参数兼容，Today Use 的 v1 worker 照常接收 `invoke`、返回结果，无需认识事件。[绑定规则](../architecture/host-events.md#action-binding) |
| 应用自己产生事实 | 在 v2 的 `events` 中描述可发布的事件，worker 在事实发生时发布。微信无需知道 Today Use、规则引擎或其他接收方的地址。 |
| 应用要自己决定订阅、取消或调用 | v2 worker 在运行中向 OIC 发出请求。应用可按处理需要调整订阅并调用 OCR。同一事实可以独立触发 Today Use 的普通 Action。 |

## 最小发布者

下例只监听微信。OIC 加载时直接启动根 `runtime`，即使没有任何 Action，也不必等第一次工具调用。

```yaml
version: 2
app:
  code: wechat
runtime:
  command: ["./wechat-worker"]
events:
  message_received:
    description: 收到一条微信消息
    payload_schema:
      type: object
      required: [sender, content]
      properties:
        sender: {type: string}
        content: {type: string}
```

该事件的一份业务正文如下。

```json
{"sender":"小林","content":"今晚八点开服"}
```

- `events` 是可选的发布目录，键为 App 内的事件名，可用 `description` 说明含义。OIC 按实际实例登记来源。OIS 可把它按原名或别名发布到 Service。示例的本地事件名为 `message_received`，授权目录中的 `wechat.message_received` 表示 Service `wechat` 的事件成员 `message_received`。只消费事件或主动调用其他 Service 的 App 可以省略这个目录。运行时订阅的类型不必声明为自己发布的事件。
- `events.<事件名>.payload_schema` 描述该类型的业务正文。声明时，发送方按约定提供字段，接入端校验结构，字段不符时向发布者返回错误。来源实例、事件标识和交付信息由协议承载。正文中的 `sender` 是微信业务字段，不能替代 OIC 和 OIS 核验的发布身份。
- v2 可同时提供 `actions` 和 `events`。没有 Action 的 App 必须有可启动的根 `runtime.command`，允许省略 `actions`，无需虚构一个空 Action。混合 App 可复用根 worker，已有 Action 的 runtime 覆盖仍按原规则执行。OIC 将动态订阅及在途请求关联到实际发起的实例和 worker，避免向同包所有进程广播。

## 本机协议与应用端 SDK

本节描述独立 OIC 托管的 worker。应用端 SDK 连接 worker 和本机 OIC，OIC SDK 连接宿主与 OIS。已有服务直接嵌入 [OIC SDK](ois-access.md) 时，可以在进程内登记处理函数，不经过下述本机协议。

App 继续使用 stdio JSON Lines 与 OIC 通信。SDK 可负责读写帧、关联请求、分派事件及接收回执，其他语言也可直接实现协议。应用无需接入 Redis、维护 OIS 连接或持有通道凭据。

下面两段为独立应用的伪代码。实际帧和可用参数以 [OIC 处理逻辑](../../../internal/oic/active.go)与[集成用例](../../../internal/integration/events_test.go)为准。

```js
// 微信 worker。事件类型和正文与清单对应。
await oi.publish("message_received", {
  sender: "小林", content: "今晚八点开服"
})
```

```js
// 规则 worker。wechat 是目录中已获授权的来源 Service。
const sub = await oi.subscribe("wechat", "message_received", onMessage)
// 当规则不再需要这份订阅时才执行
const stop = () => oi.unsubscribe(sub.id)

// 另一次处理已经取得获准交给 OCR 的图片引用
const text = await oi.call("vision", "recognize", {image_ref})
```

SDK 可以为原有的 Action 注册提供 `action` 辅助方法。`publish`、`subscribe`、`unsubscribe`、`call` 是新增的可选操作。订阅目标、调用对象和连接地址均无需作为新字段写入应用包。

动态订阅由 OIS 核对来源、范围和接收方，生效后经目标 OIC 交给发起订阅的 worker。取消一份订阅只影响该订阅。发布受理、订阅生效、消费完成各自有独立含义。应用停止一项处理时，应保留其他处理仍需使用的共享订阅。

主动调用指明 Service、已发布成员名和参数。OIC 核实发起实例，OIS 按该实例获准的消费身份校验绑定。调用回执只完成原请求，发起者无需订阅结果。调用 OCR 的权限与读取指定原件的权限分别校验。等待期间 SDK 或 worker 继续处理其他输入、回执和取消。[调用往返与失败语义](../architecture/host-events.md)

执行器代原调用者组合多个工具时，须额外核验[受限委托](ois-access.md#delegation)。普通主动调用继续使用实例自己的身份。

<a id="transport"></a>

## 哪些传输变化对已有应用透明

[普通请求](../../../internal/oic/active.go)由 OIC 识别实际 worker。升级 OIS 和 OIC 并在 OIS 允许具体成员的[本机路径](ois-access.md#execution-grant)后，调用端仍发原 Service 请求，目标仍收到同样的 `invoke`。无需修改 `app.yaml`、业务代码、SDK 或配置地址。原先只能接收调用的应用仍只能接收调用。`target=host` 的本机管理入口不承担应用间通信。主动消费的进程 worker 还可发 `{"type":"catalog","call_id":"..." }`，由 OIS 仅返回该 App 当前获准服务的来源和可用修订。

| 两端已有能力 | 宿主可以提供什么 |
| --- | --- |
| 普通请求和应答 | 少走远端往返。仍遵守原参数、结果、权限、独立调用身份和取消语义。`screenshot` 的 PNG 相对路径仍属于采集端，读取与传输文件另需获准。 |
| 均声明并协商持续数据能力 | 按操作协商格式、方向、采样与容量、适用时段和释放方式。应用使用同一份读写约定，具体走本机进程间通信、只读共享缓冲或获准跨机传输由两端宿主选择。不能协商时只提供真实可用的普通能力。 |
| 另外支持持续操作 | 执行实例可按[持续授权](ois-access.md#execution-grant)调度程序，设备实例能独立校验、停手并确认释放。只会传帧的一端不能承诺输入控制。 |

持续数据的引用限定到原操作、来源代次、序号、采集时间、有效范围和期限。持有者释放、槽位复用或授权失效后不能再读取原引用。跨机不得传本地指针或让对方按本机路径打开文件。传输丢失要报告覆盖缺口。控制与[异步上报](../architecture/host-events.md#async-report)分开调度，不要求每帧建立 Action、Event 或订阅。

<a id="worker-delivery"></a>

## 运行时订阅与恢复

每条通道最多登记 1,024 份运行时订阅。进程型 OIC 随完整 App 快照上报 `worker_ids`，空列表表示进程已全部退出。App 卸载、进程退出或替换时，OIS 清除对应的订阅。短暂断线保留订阅，重连时按实际进程核对。命令行临时监听随连接替换失效。嵌入式 SDK 未提供进程列表时自行管理逻辑 worker 和退订。

登记、投递入队和每次重投均校验当前 `app_consumers` 授权及事件来源。凭据轮换后，仍能访问原事件的订阅自动继续。撤权或改绑来源会拒绝投递。登记时的身份摘要仅用于审计。[管理员可查询和删除运行时订阅](ois-api.md)。

### 订阅方如何接续

1. worker 发送 `{"type":"subscribe","call_id":"listen-1","service":"wechat","event":"message_received"}`。OIC 补齐实例、worker 和请求身份。首次订阅从该来源当前的位置开始，成功结果含 `subscription_id`、`active` 和初始 `cursor`。重试同一次登记沿用请求 ID，OIS 返回原订阅和起点。
2. `event` 帧含 `event_id`、`subscription_id`、`call_id`、`previous_cursor`、`cursor` 和 `payload`。先按 `event_id` 将事件幂等落盘，再以本次 `call_id` 返回 `result`。重复帧也要确认。可先持久化到本地收件箱，随后异步处理业务。每次重投使用新的 `call_id`。
3. 允许并行和乱序。仅在 `previous_cursor` 等于已保存位置时推进到 `cursor`，再依次合并已持久化的后续位置。收到较晚的帧不能跳过缺口。订阅前就应准备好接收回调，首帧可能与登记回执交错。
4. 新进程或需要补缺时，用新登记请求附带已连续落盘的 `cursor`。仍在使用旧订阅时先退订，避免并行消费两份订阅。游标绑定部署、接收通道与 Host、App、Service、事件及发布来源，覆盖范围不含短期密钥和进程 ID。篡改或跨范围使用会返回 `INVALID_CURSOR`。接收方应保存初始游标，以便首条事件丢失时也能补投。
5. OIS 在登记事务中固定回放上界，后台分批补投区间 `(cursor, 上界]`。每批的投递任务与回放进度一起提交。上界后的发布由实时路径处理。重放会再次送达部分已处理事件，订阅方须沿用原有去重记录。

### 保留与回放边界

同一个 Core 命名空间的 OIS 副本统一设置 `server.event_history_limit`。默认保留最近 100000 条发布事件，按发布位置计算。事件正文、同一事件的全部投递索引和原名映射一起清理。投递索引只存定位字段及入队前的拒绝码，已入队的结果仍查 Core。清理不取消已入队的工作，也不清除 Core 的去重记录。

后台每分钟检查一次，每批最多清理 128 条事件，积压时连续分批处理。已登记但尚未派发的回放区间会暂时阻止清理越过起点。管理员可读 `GET /api/v1/event-retention` 查看 `limit`、当前位置 `head`、已清理至 `removed_through`、保留数量 `retained` 和可选的回放起点 `replay_after`。

每个来源独立记录已清理的最后位置。从该位置开始仍可接续。更早的有效游标返回 `CURSOR_EXPIRED`，Worker 不建立新订阅，SSE 重连返回 HTTP 410，已连接的慢读者收到同码的 `error` 事件后断开。消费方应先从来源核对缺失数据，再选择新的起点。篡改或跨来源使用的游标仍返回 `INVALID_CURSOR`。

### 确认与超时

运行时事件采用有期限的至少一次投递。`server.request_timeout_ms` 限定每份投递的总窗口，等待单次确认约占四分之一。同一连接上任一次尝试的迟到确认在投递结束前仍有效。断线、失去确认或实例故障后，当前通道所有者可在租约到期后继续派发。超过总窗口需用游标恢复。该重试仅覆盖 worker 事件，普通 Action 和持久 Action 绑定仍使用单次执行保护。

| 投递状态 | 含义 |
| --- | --- |
| `unconfirmed` | 已进入派发阶段，尚无最终回执 |
| `succeeded` | 收到成功确认 |
| `delivered_unconfirmed` | 派发后结果未知，不能断言消费失败 |
| `rejected` | 授权或目标校验失败、派发前已过期，或 worker 明确拒绝。具体原因见 `code` |

<a id="dynamic-actions"></a>

## 可选扩展 · 运行中登记 Action

[Code Mode 的程序发布](code-mode.md#publication)需要在安装后新增或撤回 Action。现有 v1 从清单和启动握手确定可用 handler。目标是在选择该扩展的实例上复用宿主的登记流程，保留静态 Action 与旧包的行为。

1. worker 与 OIC、OIC 与 OIS 分别协商动态登记。worker 只能提出本实例的成员变更，提供名称、说明、输入输出契约、结果格式和不可变修订。OIC 核对实例身份、名称冲突、契约和已就绪的处理函数。不能覆盖静态管理 Action、其他实例或未授权的旧绑定。
2. OIC 将核实后的动态成员和静态成员合并到实际登记快照，沿原通道上报。OIS 核对前一修订和目标身份，返回生效范围。重复更新同一修订可查回结果，过期快照不能覆盖新修订。新增登记只报告调用所需的元数据，源码与密钥留在实例。未协商成功或未收到确认时，不向发布者报告已登记。
3. 调用仍指向 `(channel, app, action)`。OIC 将已确认的成员及修订交给对应 worker，在受信上下文中固定版本。重投核对原请求、参数和修订。同一请求改用新修订须拒绝。撤回与重连按有效快照核对，不能复活已下线的成员。

动态登记仅更新实际可用来源。OIS 另核对[托管申请或普通 Service 的发布关系](service.md#managed-publication)和成员授权，不能把新增的 Action 自动加入旧清单列出的成员范围。

## 协商与恢复

1. **先识别清单。** v1 继续使用原来的 `start`、`ready` 和 handler 校验。即便旧 worker 严格拒绝未知字段，升级后的 OIC 也必须能加载它。v1 worker 不接收新事件帧。清单版本只决定怎样解析应用定义，不能代替运行时能力协商。
2. **两段分别确认。** 对选择扩展的 worker，OIC 与 worker 在启动时确认支持的操作。OIC 与 OIS 在 WS/WSS 绑定时独立确认通道能力。只有两段都支持、实例已登记且授权通过的操作才能使用。未协商的能力向请求方明确报告不可用，不能向旧对端试发新帧。既有 Action 仍按原能力工作。
3. **区分就绪和覆盖。** 本机 worker 就绪、OIS 确认实例登记、具体订阅生效是三个可分别核对的状态。断线重连后先恢复绑定和登记，再按逻辑订阅身份接续已确认的消费位置。来源无法补回时报告缺口。新进程不能凭复用实例名接收旧进程的私有调用回执。

## 兼容性验收

- 用严格解析旧握手的 v1 App 在升级的 OIC 上执行原调用。把微信事件绑定到它已有的 Action，再确认它实际收到的仍是原有的调用格式。
- 加载上面的零 Action 包。微信主动发布一次，规则 App 收到事件，Today Use 收到普通调用。取消动态订阅再发布，Today Use 仍正常执行。
- 分别让 worker 或 OIS 缺少扩展能力。验证旧调用可用，未协商的操作明确失败且旧连接不收到无法识别的帧。再恢复连接，核对订阅覆盖位置与缺口。
