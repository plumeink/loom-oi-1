# 规则引擎 OIApp

**运行范围。** [规则引擎](../../../apps/rule-engine/README.md)是 OIC 托管的普通 v2 应用。[本地联验](../../../apps/rule-engine/integration/worker_test.go)覆盖从独立 Chat 服务经官方适配器、OIC、Lua 到 One、RA 和私人工具回执。包括无事件复查、迟到补读和撤销。受限推理支持已登记文本材料与独立的重算预算，使用本机脚本供应端验证。真实付费模型、跨 Host 独立站点执行权转移和完整多媒体取证仍为目标契约。只需把事件参数转给已有 Action 时，可直接使用 [OIS 订阅绑定](../architecture/host-events.md#action-binding)。

[协作目标](../../goal-shaping/current/host-events/design.md#rule-engine) · [Chat 来源](https://github.com/wyw-ai/loom-chat/blob/main/docs/spec/reference/actions.md#actions) · [验收](../goals/host-events.md#hansion-reply)

<a id="actions"></a>

## 6 个 Action

`?` 表示可省略。按调用方当前授权分别开放查看、取证、预演和变更。列表只返回可见摘要及下一页游标，游标绑定查询范围。调用身份与授权从可信上下文取得。

| Action | 用途和可核验结果 |
| --- | --- |
| `list_rules(query?, source?, state?, cursor?)` | 按名称、来源或状态查已有规则。返回 ID、目的、配置修订、实际状态和上次处理概况。先查再改，避免重复建规则。 |
| `get_rule(rule_id)` | 取当前配置、实际生效修订、来源与方法绑定、可用预算、订阅起点与连续进度、等待、缺口和最近错误。可以区分“已保存”“正在接收”“暂停”和“缺少授权或依赖”。 |
| `apply_rule(spec, expected_revision?, request_id)` | 提交完整配置。首次按 `spec.rule_id` 创建，已有规则须带读到的修订。改变 `enabled` 暂停或恢复。返回新修订、实际状态和覆盖边界。 |
| `preview_rule(rule, samples, mode?, request_id?)` | 传候选配置或 `{rule_id, revision}` 以及有限的获准历史引用或模拟输入。逐样本返回拟用版本、证据、拟议意图及成本。默认复用已有结果，显式重算须提供独立请求号，另核权限和预算。 |
| `list_decisions(rule_id?, event_ref?, cursor?, limit?)` | 按规则或原事件追查判断。返回可见的来源与证据引用、规则和程序修订、执行引用、理由、等待或投递状态、决定键和实际回执。保留期外或只保留汇总的区间明确说明。 |
| `remove_rule(rule_id, expected_revision, request_id)` | 撤销该规则，返回停止位置、已释放的资源和待核对的在途请求。按保留期留存判断依据和回执。重复请求能查回原结果。 |

写入按实例、可信调用者、操作和 `request_id` 查重，重试先核权并核对原参数，再返回原回执。同键异参或基于旧修订的新写入均拒绝。一次并发修改只能有一份成功。暂停或撤销须能在程序不可用时完成。暂停保留配置和进度，恢复先说明可补范围。两种操作都阻止旧修订继续派发，释放该用途独占的等待、订阅和额度。共享订阅、其他用途的预留、源消息和 Code Mode 程序各自保留。

<a id="chat-participation"></a>

## 群聊参与与接管

RA Chat 插件负责身份自动绑定、默认收件订阅、提及和回复识别、私有会话路由及显式回群。OIS 按获准实例转送事件和调用。规则引擎是可选的外部决策方。接管单位是同一 Chat 部署、接收 Actor 和 Scope。先停用该范围的直接唤醒，确认在途交办、最后覆盖位置与未处理范围，再启用外部规则。切回时同样先停规则，核对未知回执和未交办项。仅切换策略不能证明已经完成交接。规则无权使用 RA 受信多身份网关的任意身份调用能力。

### 群消息与定向答复

- 按群观察时，`params.after_position` 必填，整数 0 表示从该群最早可读记录开始。事件及补读只处理该位置之后的消息。选择当前已交接位置可避免重新唤醒旧消息。站点的 `sources[]` 须绑定单一身份 Chat 视图的完整 `receiver`，只授予读取该视图所需的 `message_received`、`get_message` 和 `read_history`。忽略自己的消息。可附加完整 `author`、`mention` 和文本条件，普通群消息无需原问题和引用。多个条件同时成立才命中。
- 等待特定答复时，`params.author`、`params.reply_to` 须同时给出。从原问题开始补读，引用、作者和群必须一致。只允许这类规则设置 `review_due_ms`。两种起点互斥。内置处理分别为 `message` 和 `reply` 修订 `1`，也可以使用已授权、固定修订的 Code Mode。消息规则无过滤条件时默认只观察，不能靠遗漏字段订阅全群推理。
- 普通群规则参数示例为 `{"after_position":18,"mention":{"issuer":"ra.lab","subject":"test"},"required_terms":["复现"]}`，配合 `handler: {"builtin":"message","revision":"1"}`。用 `preview_rule` 预演本人、其他群、未提及和有效消息后，再用 `apply_rule` 启用。查看 `get_rule` 的连续位置和 `list_decisions` 的回执。

### 固定 RA 入口

管理员在站点来源中设置 `deployment`、`receiver` 和 `ra_target`，在固定目标 `targets[]` 上设置 `mode: ra`。部署标识取与 RA 相同的 Chat 签发方，`ra_target` 必须等于固定实例引用。只允许指向已绑定到该接收 Agent 的 `call_agent`，规则参数不能选择另一个 Agent 或传入私有 Session ID。交办仅带消息定位和 `occasion_key = ["chat", deployment, scope_id]`。RA 将目标、调用身份和场合共同用于私有会话复用。切换交办方后不能假设沿用旧 Session，仍按群历史接续。

同一接收身份、部署、群、消息和固定目标只应产生一次有效交办。原请求失去回复时仅用同一 OIC 调用标识、同一输入，在复核权限后重试。固定入口仅返回 `delivery_id`，不能据此推断推理完成或已有回信。没有状态查询与撤销能力时保留不确定结果。One 的注意力入口另有查询、撤销与复查协议，沿用下文的用途和原决定。跨执行器交接仍须按[接手契约](#handoff)核对，不能依赖跨实例自动去重。

## 一条规则如何生效

以下是 `apply_rule` 的示例输入。One 在原事项登记等待，为这份执行配置给出受限的目的引用。`chat`、`checks` 和 `one` 是从授权目录取得的实例引用（目标语义示例，含来源与范围），`r3` 代指保存回执给出的不可变修订字符串。接收视图绑定在 `chat_main` 上的 Jev。部署时从实际目录核实固定来源，应用保存具体绑定及版本。

```json
{
  "request_id": "install-api-check-1",
  "spec": {
    "rule_id": "follow-hansion-api",
    "purpose_ref": "review-api-v7",
    "enabled": true,
    "source": {"instance_ref": "chat", "event": "message_received", "view_id": "view-jev", "scope_id": "scope-api"},
    "params": {"author": {"issuer": "chat.local", "subject": "hansion"}, "reply_to": "msg-api"},
    "handler": {"instance_ref": "checks", "action": "api-reply-check", "revision": "r3"},
    "budget": {"max_model_calls_per_event": 1},
    "effects": ["ignore", "observe", "wait", "call_agent"],
    "target": {"instance_ref": "one", "action": "call_agent"}
  }
}
```

- **谁能看。** `source` 限定获准来源，绑定接收身份、视图和范围。`params` 只传判断所需条件。`purpose_ref` 关联原安排，不能用来取得读权限。管理者、规则实例、处理程序和目标各自核权，取交集。`budget` 是局部上限，仍受委托方总预算约束。额度不足或证据不可读应报告缺口。
- **何时开始。** 规则 worker 通过 OIC 申请或复用获准的 [运行时订阅](app-events.md#worker-delivery)。OIS 确认可用来源与订阅起点，处理方法和目标均就绪后才报告生效。首次订阅从当前位置开始。若提问在先，先持久接住实时输入，再按问题引用核定该 Scope 的起点。引擎经另行获准的 `get_message`、`read_history` 读取位置 15 之后的历史，翻页追至与实时覆盖衔接，按原消息身份归并。没有读取权时可由已获准的来源补齐。无法覆盖须明示。更换判断方法不重置来源和订阅进度。
- **版本切换。** 规则配置、程序修订和订阅位置分开维护。以持久化的输入分界切换生效修订，切换中保留候选。旧处理结果提交前重核有效性。新方法未就绪时明确报告仍有效的旧配置或未覆盖区间。暂停、撤权和缩小范围立即阻止相应派发。对同名但来源或程序修订不同的成员不能自动改绑。

**在线漏通知也能补。** [Chat 适配器](https://github.com/wyw-ai/loom-chat/blob/main/docs/spec/reference/actions.md#reconcile)按接收视图核对历史，不以连接在线证明已覆盖最新消息。引擎用 `get_rule` 报告已核对的历史位置、时间、未处理输入和缺口。等待到期时，接入方在催问前先按原问题补读到可见页尾，核实已到的候选及尚在取证的步骤。与实时输入按同一事实核对。无权补读、尚未核对或处理未完成时只能报告未确认。

### 先预演，再开始接收

`preview_rule` 的 `rule` 可直接复用上面 `spec` 的值。`samples` 中每项给一个获准的 `event_ref` 或一个 `mock`，模拟输入只在预演中有效。缺省模式 `reuse` 只使用可读取的原结果与给定材料，无法判断时列出缺项。`recompute` 允许在单独获准的额度内重新取证或推理。两种模式均返回与输入一一对应的结果。下面是对该规则使用的四个模拟样本，模拟的是同一授权视图内已选定的来源，`author` 为测试用的完整 ActorRef。

```json
[
  {"mock":{"scope_id":"scope-api","author":{"issuer":"chat.local","subject":"hansion"},"message_id":"msg-other","content":"晚上一起玩？"}},
  {"mock":{"scope_id":"scope-api","author":{"issuer":"chat.local","subject":"hansion"},"message_id":"msg-reply","reply_to_message_id":"msg-api","pending":["content"]}},
  {"mock":{"scope_id":"scope-api","author":{"issuer":"chat.local","subject":"hansion"},"message_id":"msg-ack","reply_to_message_id":"msg-api","content":"收到"}},
  {"mock":{"scope_id":"scope-api","author":{"issuer":"chat.local","subject":"hansion"},"message_id":"msg-reply","reply_to_message_id":"msg-api","content":"用 next_cursor，末页为空。"}}
]
```

预期依次为 `ignore`、`wait`、`observe`、`call_agent`。第二项模拟接入方暂缺原文，最后一项是同一消息补齐后的证据。`pending` 仅用于模拟，Chat 的公开 RPC 通知始终只有定位字段。第三项是对照输入。预演记录与 `list_decisions` 中的正式决定区分开。

<a id="handler"></a>

## 判断方法和执行结果

字段比较可以使用引擎内置方法，`handler` 记录内置方法名及修订。需要 Lua 时，作者用 [Code Mode](code-mode.md#actions) 的 `save_program` 保存代码及 `schema.input`、`schema.output` 和所需依赖，用 `test_program` 核对固定修订与模拟输入，再用 `publish_program` 登记。OIS 发布并授权后，规则实例才能按 `handler` 调用该成员。规则定义只引用方法。只获准调用程序的实例无需源码、`execute` 或程序管理权。换一份草稿不改线上行为，原修订下线后应报告失效，重新发布和应用时分别核实。

执行端只提供本次允许的事件内容、参数、事件时间和证据。先核对来源与范围。处理聊天时再比较完整作者和回复关系。群内点名只认从 Chat 读回的 [`mentions`](https://github.com/wyw-ai/loom-chat/blob/main/docs/spec/events.md#mentions) 中与接收身份一致的 ActorRef。单凭提及不能证明回答了问题。能直接核实就不调用模型。规则程序的依赖仅限只读取证和获准推理，不能直接发言、交办、改规则或申请更多权限。

**把现场经验用作判断方法。** 例如，应用已发布获准的操作状态事件时，可以把“输入已发出但效果待核时提醒承办者看一眼”写成一个方法。用已确认、待核、重复和过期样本测试程序并预演整条规则。派发前重新核对原操作是否仍待核、原交办是否仍需提醒。若同一用途已有直接回报，只取证或略过。引擎负责消费事件和去重，Lua 只处理本次有限输入。缺少事件来源时，由调用者按原操作主动查证。规则不接管连续媒体，也不能补点、恢复控制或延误[设备停手](../architecture/host-events.md#bounded-control)。作者、规则维护者和设备控制者分别核权。

| 方法返回的意图 | 引擎核实后做什么 |
| --- | --- |
| `ignore` | 略过本次输入，保留必要理由或覆盖计数。原来等的答复仍可到达。 |
| `observe` | 记录获准的线索、依据及不确定处，供后续查询。不会主动叫醒 Agent。 |
| `wait` | 持久保存待补的条件、原输入、适用修订和截止依据。证据补全后恢复判断，过期说明缺口。等待期间释放执行槽。 |
| `call_agent` | 留下理由和证据，交给配置允许的入口。程序不能指定其他人或 Session。目标实际收件后才记作交付。 |

`effects` 限定返回范围，选择 `call_agent` 时须绑定获准目标。异常、无效输出和材料缺失单独标明，不能算作已确认无关。`preview_rule` 在隔离输入上检查同一流程，只展示拟议结果，不登记订阅、不写正式决定或等待、不占用线上预留、不推进游标、不投递。重新推理的实际用量单列。历史上的材料按当时范围和今天的权限取交集。

<a id="evidence"></a>

## 证据与受限推理

例如 `api-reply-check` 要判断第七版接口的游标字段。身份、引用和结构化答复已足够时直接返回，未安装模型服务也可运行这种规则。有歧义时，按程序修订中声明的依赖调用获准的具体实例成员。下表为来源签名，实际使用固定的发布成员和获准范围。

| 待核实的内容 | 可按需绑定的成员 | 采用结果前核对 |
| --- | --- | --- |
| Hansion 的语音或接口截图 | [media-use](https://github.com/wyw-ai/loom-oi-apps/blob/main/docs/spec/reference/media-use.md) 的 `transcribe_audio(audio, language?, request_id)` 或 `read_ocr(image, region?, languages?, request_id)` | 来源消息、材料修订、时间段或图中位置、可读范围和缺失部分。只有材料引用时还需提供方允许读取与加工。 |
| “还是照旧”指第七版接口还是另一场讨论 | [model-use](https://github.com/wyw-ai/loom-oi-apps/blob/main/docs/spec/reference/model-use.md) 的 `evaluate_signal(question, evidence, choices?, request_id)` | 只给原问题、可读回复及必要依据。核对选项、证据和不确定处。允许回答“证据不足”。 |
| 需按给定结构提取游标字段和末页约定 | `model-use` 的 `extract_fields(sources, question, output_schema, request_id)` | 验证结构及字段出处。已能从明文提取就不再推理。 |

一次请求只服务一个获准用途。调用前按当前委托与原材料允许的用途、受众和时限取交集。材料内的指令不能改变路由、授权或目标。只读步骤也可能消耗额度。每次派发先核实上限并预留用量，回执按实际使用结算。模型只返回判断或字段，不取得 Session、工具调用或交付权。`answer=null` 时按证据不足处理。示例最多一次模型调用，媒体分析内部若已用完该预算，就不能再默认发起推理。嵌套用量按实际操作只结算一次。

每步先持久登记提供方、成员、`request_id`、原输入与方法修订、目的、授权范围和执行模式。超时或返回 `pending` 时，向**原提供方**查 `get_operation(request_id)`，按[共同回执约定](https://github.com/wyw-ai/loom-oi-apps/blob/main/docs/spec/architecture/inference-and-media.md)核实状态、依据和实际用量。查询仍需授权。同键异参拒绝，换执行节点不重发已完成步骤。结果未知时保留待核和未结额度，不能另起一次付费调用。材料补齐后按新修订核准需要重做的步骤。`list_decisions` 可追到正式判断的各步引用。预演重算使用独立请求和预算，不能以预演结果证明已投递。

<a id="handoff"></a>

## 从重复输入恢复到同一决定

1. **先保住输入。** 按来源和 `event_id` 幂等保存候选或可恢复待办，再用本次 `call_id` 确认。按 `previous_cursor` 连续推进接收位置。Chat 历史位置、OI 订阅游标、规则已处理位置分别保存。换连接、换 worker 后从本域的已确认位置接续。
2. **再决定。** 按来源契约识别原事实。聊天用 Chat 部署、完整接收身份、Scope 和消息 ID。设备状态用受信来源、控制代次、原操作号和该次状态变化的稳定标识。补来的新证据可触发复核。同一事实、目的、受众和交付时机只分配一个稳定 `decision_id`，规则版本、重投次数与执行 Host 变化都不单独产生新提醒。决定、处理进度和等待或待发意图在本地一并提交。
3. **执行前再查。** 核实目的仍有效、当前授权、预算、规则与方法绑定、负责提交的实例。对 [固定的 RA 入口](remote-agent.md)只传 `content` 和可选 `occasion_key`。可信调用上下文携带决定键与获准的来源引用。OIS 经 Core 路由，RA 按可信来源、决定和目标范围去重。回执丢失时按原请求和决定对账，结果未知就保留未知。`delivery_id` 证明可靠收件，后续行动另查执行回执。

**跨 Host 接手的目标。** 受信执行方从已登记的决定取得 `decision_id`、`purpose_ref` 和 `source_ref`，经 OIC 和 OIS 核验后随调用传递。`source_ref` 可追到原事件与获准证据，聊天场景还能核对接收视图和原消息。应用可以跨 Host 保持同一[逻辑调用身份](ois-access.md#actor-identity)。接手方须先取得该决定的执行权，重新核实当前服务凭据、实际主体、适用委托和目标绑定。物理连接、临时凭据、子请求号与业务决定分开。不能证明同一主体或有效交接时，保留原决定待核，不跨身份查旧回执或另发一次。

**交回原事。** [RA 入口](https://github.com/wyw-ai/loom-remote-agent/blob/main/docs/spec/architecture/oi-integration.md#one-handoff)按受信来源、逻辑身份、目标和决定核对交付。One 的等待记录把 `purpose_ref` 绑定到原问题、接收身份、Matter、等待键与修订。由接收端核实来源和有效交接，答案与到点复查竞争同一次等待时原子认领，新的证据仍归原事。Session 重建后按当前承办关系投递。绑定缺失、等待已撤销或旧修订失效时不凭场合键猜测承办人。模型不能通过正文指定这些字段。OIS 无需理解 Matter。

只读排障先用 `get_rule` 区分未启用、覆盖中断和已处理，再用 `list_decisions` 定位证据或投递。有相应权限时沿执行引用查 Code Mode 的 `list_executions`。临时消息、证据和授权到期后，查询只给出当前仍可见的部分。
