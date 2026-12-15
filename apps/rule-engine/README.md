# 规则引擎

这个 v2 OIApp 在一个接收身份下持续核对聊天答复。它通过 OIC 订阅消息定位事件，按原问题补读历史，交给内置字段比较或已发布的 Code Mode 判断，最后根据规则配置决定是否请求一次唤醒。一个实例用一份独占 SQLite 文件和一个可信管理身份。Python 3.10 以上即可运行，安装目录包含 `app.yaml`、`worker.py`、`rule_engine.py` 和 `state.sql`。

## 本地验收

在 loom-oi 根目录执行下列 PowerShell 命令。Go 联验用临时数据库和进程内 Redis 测试服务器。[测试助手](integration/life.py)在本机启动独立的 Chat 和 One。OIS、OIC、官方 Chat 适配器、Code Mode、规则引擎和受信收件适配器均为实际程序。模拟的是两位用户发出的聊天请求。无需接通外部模型或其他真实账号。

```powershell
python -B -m unittest discover -s apps/rule-engine/tests -v
cargo build --locked --manifest-path apps/code-mode/Cargo.toml
cargo build --locked --manifest-path ../loom-one/Cargo.toml
$env:LOOM_TEST_CODE_MODE = (Resolve-Path apps/code-mode/target/debug/loom-code-mode.exe).Path
$env:LOOM_TEST_ONE = (Resolve-Path ../loom-one/target/debug/loom-one.exe).Path
$env:LOOM_TEST_CHAT_ROOT = (Resolve-Path ../loom-chat).Path
go test ./apps/rule-engine/integration -count=1 -v
```

[集成测试](integration/worker_test.go)保存并发布 Lua 程序，预演普通回复，订阅指定来源，Hansion 先发无关消息，再引用原问题并重试一次。验收核对事件位置、原消息、决定键和 One 的持久化收件回执。同号重试只得到原回执，未经授权的用途被拒绝。另有乱序、补读重叠、重启、撤销、共享订阅、证据缺失和交付结果未知的独立测试。

## 配置

为 OIS 启用 Core 事件和运行时订阅。通道的 `app_consumers.rule-engine` 只授权读取 Chat、调用指定判断成员和固定目标。规则管理 Service 仅向管理员提供 [六项 Action](app.yaml)。下例假设该 Service 为 `rules`，管理凭据来自 `RULE_TOKEN`，OIC 将管理身份放在可信调用上下文中。每个 Chat Service 绑定单一完整接收身份和视图。

```yaml
app_config:
  rule-engine:
    operator: consumer:rules:RULE_TOKEN
    db: /srv/loom/rules.sqlite
    sources:
      - {service: chat, event: message_received, view_id: view-jev, scope_id: scope-api, channel: host, app: loom-chat, source_event: message_received}
    handlers:
      - {service: checks, action: api-reply-check, channel: host, app: code-mode}
    targets:
      - {service: one, action: call_agent, channel: host, app: one-attention}
  one-attention:
    operator: consumer:one:RULE_ATTENTION
    token_file: /srv/loom/secrets/attention.token
    port: 7800
```

每条绑定中的 `channel` 与 `app` 必须等于真实来源。事件可重命名，服务成员的 Action 须与实例 Action 同名。若发布的服务有绑定版本，在该项配置 `binding_revision`。可额外用 `handlers[].revision` 钉住运维允许的程序版本。判定输入始终传 `__program_revision`，Code Mode 再次核对实际修订并禁止程序调用子工具。

## 从问题到收件

1. 用 `list_rules` 查重。按[规则示例](../../docs/spec/reference/rule-engine.md#actions)写入，`handler.revision` 用真实发布回执替换。也可用 `{"builtin":"reply","revision":"1"}`，在 `params.required_terms` 给出需要同时出现的词。先用 `preview_rule` 在样本上检查。调用 `apply_rule` 保存配置，`get_rule.state=active` 表示订阅、当前目录及历史核对已成功建立。变更使用新请求号并带读到的整数修订。暂停时提交完整配置并设 `enabled=false`。删除用 `remove_rule`。
2. 接收 `message_id`、`scope_id`、`position` 定位字段。事件落盘后确认，乱序时等待前序位置。每隔约三秒按 `get_message` 和 `read_history` 从提问位置补读，缺少权限、材料不可读或历史断档时报告缺口。处理前核对来源、作者的完整 ActorRef 及被回复的消息。缺少正文时进入等待，`params.wait_ms` 默认五分钟，允许一秒到一天。到期只报告证据不足。
3. 已获准的 Lua 接收 `input.event` 和 `input.params`，仅返回 `effect` 和 `reason`。规则可允许 `ignore`、`wait`、`observe` 和 `call_agent`。引擎自行生成决定键，按目的、接收视图、消息和固定目标去重。只向配置的目标发送 `occasion_key` 及携带原消息定位和目的引用的 `content`。用 `list_decisions` 查询证据、版本和回执。收到 `delivery_id` 才记作已交付，丢失回执后保持 `unknown`，不会自动补发。
4. 本版本仅支持 `reuse` 预演、字段判断和纯 Lua。未接入付费推理、跨 Host 的决定接管和 RA 交付结果对账。

## 接入 One

将 [one-attention](attention/app.yaml) 部署到 One 所在的受信主机，仅把 `one.call_agent` 的独立消费凭据 `RULE_ATTENTION` 配给规则实例。禁止将此入口直接给模型或通用工具。将独立的 `ONE_ATTENTION_TOKEN` 写入本机受保护的 `attention.token` 文件，至少 32 个随机 ASCII 字符，且与 OIS 凭据、Chat 凭据分开。端口设为 One 当前的监听端口。One 另需为本次目的配置 `ONE_ATTENTION_JSON`，如 `{"v7":{"receiver":"alice","scope":"scope-api"}}`，以及 `ONE_CHAT_URL`、`ONE_CHAT_TOKEN` 和对应的 `ONE_ISSUER`。

适配器仅调用同机 `POST /internal/attention`。One 按注册用途限制范围，以配置的接收人回查原消息。持久收件回执只证明 One 已接收本次决定，后续 RA 执行须另行核对。
