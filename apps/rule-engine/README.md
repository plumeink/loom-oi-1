# 规则引擎

这个 v2 OIApp 在获准的接收视图下持续核对普通群消息或特定答复。它通过 OIC 订阅消息定位事件，按已交接位置或原问题补读历史，交给内置字段比较或已发布的 Code Mode 判断，最后根据规则配置决定是否请求一次唤醒。一个实例用一份独占 SQLite 文件和一个可信管理身份。Python 3.10 以上即可运行，安装目录包含 `app.yaml`、`worker.py`、`rule_engine.py` 和 `state.sql`。

## 本地验收

在 loom-oi 根目录执行下列 PowerShell 命令。离线测试使用进程内 Redis。完整联验需在当前 Python 环境安装同级 loom-chat/requirements.txt，配置隔离的 LOOM_TEST_DATABASE_URL（允许建库）和 LOOM_REDIS_URL。每次自动创建和清理 Chat 临时库和独立的事件流。[测试助手](integration/life.py)启动本机 Chat、One、RA 和脚本模型。OIS、OIC、官方 Chat 适配器、Code Mode、规则引擎和受信收件适配器均为实际程序。无需接通外部模型或真实账号。Python 的推理用例另需同级 loom-oi-apps 及 model-use 的 jsonschema 依赖，缺少时会标明跳过。

```powershell
python -B -m unittest discover -s apps/rule-engine/tests -v
cargo build --locked --manifest-path apps/code-mode/Cargo.toml
cargo build --locked --manifest-path ../loom-one/Cargo.toml
cargo build --locked --manifest-path ../loom-remote-agent/Cargo.toml --bin loom-harness
$env:LOOM_TEST_CODE_MODE = (Resolve-Path apps/code-mode/target/debug/loom-code-mode.exe).Path
$env:LOOM_TEST_ONE = (Resolve-Path ../loom-one/target/debug/loom-one.exe).Path
$env:LOOM_TEST_RA = (Resolve-Path ../loom-remote-agent/target/debug/loom-harness.exe).Path
$env:LOOM_TEST_CHAT_ROOT = (Resolve-Path ../loom-chat).Path
go test ./apps/rule-engine/integration -count=1 -v
```

[集成测试](integration/worker_test.go)的 `TestRuleEngineInstance` 可单独通过 Go 与 Python 运行，验证实例自动发布、调用和来源离线时阻断规则。配置上面的四个环境变量后，`TestHansion` 保存并发布 Lua 程序，先等没有新消息时的一次到期复查，再让 Hansion 发无关消息、引用原问题并重试一次。本机代理故意丢掉两次 One 已收件的响应，规则引擎按原决定号回查。验收核对两个私人回合的完成状态、决定键、实际 RA 运行号、One 的 time.query 工具调用号和主对话零消息。同号重试只得到原回执，未经授权的用途被拒绝。同一订阅还覆盖另一个三人群。从交接位置开始，不重放旧消息，跳过本人发言和未提及的消息，只记录另一位成员未引用原文的提及，不额外唤醒 One。固定 RA 入口的重试、目标绑定和去重另由单元测试验证。

## 配置

为 OIS 启用 Core 事件和运行时订阅。OIC 上的 App 就绪后发布实例，实际 `instance_ref` 取自受权目录中各行的 `id`。以下 `inst-chat`、`inst-code`、`inst-attention` 和 `inst-rules` 都是示意值，部署时请替换为该 OIS 返回的完整实例引用。每个 Chat 实例绑定单一接收身份和视图。

OIS 在 `instance_grants` 中按实例授权操作和事件。通道上的 `app_consumers.rule-engine` 进一步约束这个应用可访问的实例。管理员独立使用 `RULE_TOKEN` 管理[六项 Action](app.yaml)，引擎调用判断程序的凭据没有发布程序的权限。

```yaml
channels:
  host:
    expected_host_id: host
    credential_env: RULE_HOST
    app_consumers:
      rule-engine:
        instances: [inst-chat, inst-code, inst-attention]
        credential_env: RULE_CHECK
        credentials: {inst-chat: CHAT_READ, inst-attention: RULE_ATTENTION}
instance_grants:
  - {channel: host, app: loom-chat, actions: [get_message, read_history], events: [message_received], access: {credential_env: CHAT_READ}}
  - {channel: host, app: code-mode, actions: [api-reply-check], access: {credential_env: RULE_CHECK}}
  - {channel: host, app: one-attention, actions: [call_agent, get_attention, revoke_attention], access: {credential_env: RULE_ATTENTION}}
  - {channel: host, app: rule-engine, actions: [list_rules, get_rule, apply_rule, preview_rule, list_decisions, remove_rule], access: {credential_env: RULE_TOKEN}}
```

OIC 在应用配置中固定实例来源和允许的目标，并把管理身份放入可信调用上下文。

```yaml
app_config:
  rule-engine:
    operator: consumer:inst-rules:RULE_TOKEN
    db: /srv/loom/rules.sqlite
    sources:
      - {instance_ref: inst-chat, event: message_received, view_id: view-jev, scope_id: scope-api, channel: host, app: loom-chat}
    handlers:
      - {instance_ref: inst-code, action: api-reply-check, channel: host, app: code-mode}
    targets:
      - {instance_ref: inst-attention, action: call_agent, channel: host, app: one-attention}
  one-attention:
    operator: consumer:inst-attention:RULE_ATTENTION
    token_file: /srv/loom/secrets/attention.token
    port: 7800
```

每条绑定中的 `channel` 与 `app` 必须等于真实来源。事件和 Action 沿用实例发布的名称。引擎按 `instance_ref` 与事件名共享订阅，调用时指定 `target=instance`、`instance_ref` 与 `expected_source`。若发布实例有绑定版本，在该项配置 `binding_revision`。可额外用 `handlers[].revision` 钉住运维允许的程序版本。判定输入始终传 `__program_revision`，Code Mode 再次核对实际修订并禁止程序调用子工具。

## 普通群消息

RA Chat 插件默认可以独立收件。只有在指定身份和群已交给外部规则、核对了交接位置及在途交办之后才启用此路径。按[群聊参与与接管](../../docs/spec/reference/rule-engine.md#chat-participation)配置。以下片段使用单身份可读视图、固定 RA 入口，授权目录及凭据应按实际部署填写。

```yaml
sources:
  - instance_ref: inst-chat
    channel: host
    app: loom-chat
    event: message_received
    view_id: view-test
    scope_id: group-dev
    receiver: {issuer: ra.lab, subject: test}
    deployment: lab-chat
    ra_target: inst-test
targets:
  - {instance_ref: inst-test, action: call_agent, channel: ra-main, app: remote-agent, mode: ra}
```

```json
{
  "request_id": "install-test",
  "spec": {
    "rule_id": "test-requests", "purpose_ref": "reproduce", "enabled": true,
    "source": {"instance_ref":"inst-chat","event":"message_received","view_id":"view-test","scope_id":"group-dev"},
    "params": {"after_position":18,"mention":{"issuer":"ra.lab","subject":"test"},"required_terms":["复现"]},
    "handler": {"builtin":"message","revision":"1"},
    "effects": ["ignore","observe","wait","call_agent"],
    "target": {"instance_ref":"inst-test","action":"call_agent"}
  }
}
```

## 从问题到收件

1. 用 `list_rules` 查重。按[规则示例](../../docs/spec/reference/rule-engine.md#actions)写入，`handler.revision` 用真实发布回执替换。也可用 `{"builtin":"reply","revision":"1"}`，在 `params.required_terms` 给出需要同时出现的词。先用 `preview_rule` 在样本上检查。调用 `apply_rule` 保存配置，`get_rule.state=active` 表示订阅、当前目录及历史核对已成功建立。变更使用新请求号并带读到的整数修订。暂停时提交完整配置并设 `enabled=false`。删除用 `remove_rule`。
2. 接收 `message_id`、`scope_id`、`position` 定位字段。事件落盘后确认，乱序时等待前序位置。每隔约三秒按 `get_message` 和 `read_history` 从提问位置补读，缺少权限、材料不可读或历史断档时报告缺口。处理前核对来源、作者的完整 ActorRef 及被回复的消息。缺少正文时进入等待，`params.wait_ms` 默认五分钟，允许一秒到一天。到期只报告证据不足。
3. 已获准的 Lua 接收 `input.event` 和 `input.params`，仅返回 `effect` 和 `reason`。规则可允许 `ignore`、`wait`、`observe` 和 `call_agent`。可选 `params.mention` 使用完整 ActorRef 匹配 Chat 的 mentions。引擎按目的、接收视图、消息和固定目标去重。只向配置目标发送 `occasion_key` 和带有原消息定位、目的及可选复查时刻的 `content`。
4. 可选 `params.review_due_ms` 是 UTC 毫秒时间戳。即使未收到事件，到了该时刻也要先从原问题补到可见页尾。有断档、待处理输入或待核材料时不据此提醒。未核实答复时，允许唤醒的规则只请求一次私人复查。One 在实际交给 RA 前再次查历史。此后若确认迟到的答复，沿同一目的保留独立证据和回执。
   同一条规则换问题、作者、指定收件人、来源、目的或目标实例时，按新条件重新检查历史。旧决定和回执留在原修订下，不再充当新问题的答复。只调整复查时间时保留已核实的来信，撤销不再需要的旧复查。多条规则共用一次复查时，最后一条规则停止后才撤销。
5. 用 `list_decisions` 查看证据、修订、`status`、`receipt` 及 `reconciliation`。交付回执丢失时按原键查询。只有受信入口明确返回 `absent`、从未确认收件且授权和材料仍有效，才允许同键再试，总计至多四次。目标绑定改变时停止派发。暂停或移除最后一个使用该决定的规则会持久登记撤销，原入口确认后方可标为已撤销。看 `pending_confirmation` 可识别仍待核对的工作。

## 核证和重算

普通字段和纯 Lua 不需要模型。仅当已有判断返回 `observe` 且显式配置 `spec.signal` 时才考虑受限推理。示例使用 `signal={"instance_ref":"inst-signals","action":"evaluate_signal","model_ref":"small","revision":"r1"}` 和 `budget.max_model_calls_per_event=1`。在应用配置 `signals` 列表为该项追加固定的 `channel`、`app=model-use`、与规则一致的 `source` 及 `purpose_ref`、判断问题 `question`、授权编号 `grant_id`、截止时间 `expires_ms`、总次数 `max_live_calls` 与 `max_preview_calls`。两个上限独立，未配置时为零。由管理员为原提供方配置与 `rule_engine.material(msg)` 一致的文本材料引用、读取期限和使用范围。该函数按完整来源、消息、作者、回复关系和正文版本生成引用。引擎不把任意消息正文直接交给模型。必须同时获准调用同一提供方的 `evaluate_signal` 和 `get_operation`。

先持久预留一次调用，模型答复只能为 yes、no 或证据不足。核验模型、修订和证据索引，超时或重启只按原 `request_id` 查原操作。结果不明保留待核。正式用量可从 `list_decisions.inference` 查回。预演默认 `reuse`。需重算时由管理员明确配置 `allow_recompute=true`，调用 `preview_rule` 时提供 `mode=recompute` 和独立的 `request_id`。重算按现有权限重读原材料，不产生交付决定。

## 接入 One

将 [one-attention](attention/app.yaml) 部署到 One 所在的受信主机，仅把 `one.call_agent` 的独立消费凭据 `RULE_ATTENTION` 配给规则实例。禁止将此入口直接给模型或通用工具。将独立的 `ONE_ATTENTION_TOKEN` 写入本机受保护的 `attention.token` 文件，至少 32 个随机 ASCII 字符，且与 OIS 凭据、Chat 凭据分开。端口设为 One 当前的监听端口。One 另需为本次目的配置 `ONE_ATTENTION_JSON`，如 `{"v7":{"receiver":"alice","scope":"scope-api"}}`，以及 `ONE_CHAT_URL`、`ONE_CHAT_TOKEN` 和对应的 `ONE_ISSUER`。

同一受限实例发布 `call_agent`、`get_attention` 和 `revoke_attention`，分别调用同机 `POST /internal/attention`、`/internal/attention/status` 和 `/internal/attention/revoke`。使用到期复查时在 One 的对应目的下增加 `question`（原提问消息 ID）和 `author`（预期答复者的完整 issuer 与 subject）。`delivery_id` 只确认收件。`receipt.state=completed` 表示 RA 已处理，`receipt.ra` 提供运行、投递和事件编号。工具结果只给出受信回执引用。混合输入不将整轮工具归因于某一条决定。外发、对方收到和履约仍需相应的独立证据。

Worker 在整个生命周期独占与数据库同目录的 .owner 文件。换进程时先停原实例，保留同一账本、逻辑管理身份及受信实例绑定。新进程从持久游标、待办和原决定继续。并发占用和身份变更会被拒绝。此互斥只覆盖同一可锁定文件，不能防止独立复制的两个站同时写入。跨站切换须由部署侧先隔离旧执行者，当前联验不证明跨机故障自动接手。旧版没有派发记录的决定不推断新增重试或撤销权。
