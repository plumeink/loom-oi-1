# 通过 App 实例管理 Remote Agent

**目标契约，按需启用，默认关闭。** RA 通过内嵌 OIC SDK 提供 `remote-agent` App。下列 28 个 Action 是可发布目录。发布方只选择需要的成员。Agent 管理 RA 时只接入获准的管理实例，按需查找和调用，无需手填来源或向模型一次注入全部 Action。已有固定入口和 `ra-home` 文件访问不能据此扩展授权。RA 侧的字段约束、生效时机和权限策略见 `wyw-ai/loom-remote-agent` 的 `docs/spec/reference/agent-management.md`。

[双向接入](ois-access.md#ra-entry) · [调用与副本](../architecture/host-events.md#ra-management) · [验收](../goals/host-events.md#ra-management)

## 谁提供哪种能力

| 操作 | 提供方和边界 |
| --- | --- |
| 当前 Agent 在已有授权内维护自身 | RA 内置 `loom.self`，由 Run 确定唯一目标。当前 Run 的 `refresh_context` 也留在 RA，按范围刷新指令、工具或 Skill 摘要。二者均不登记为 OI 成员。 |
| 管理 RA 资源或向其投递 | RA 登记 `remote-agent`，按需分开发布查询、修改、投递等成员。即使调用方就是该 RA 中的 Agent，也要按实际身份重新核权。 |
| 按文件编辑 RA 定义 | `ra-home` 独立提供受限的 `list_directory`、`read_file`、`write_file`，路径映射到 RA 资源。没有 Pod 文件系统或 Shell 权限。 |
| 管理 OI 资源 | [`loom-oi`](../goals/service-management.md) 盘点获准的实例与成员，[`oic`](packages.md#oic-management) 管理设备和应用包，[`workspace`](ra-workspaces.md) 管理项目。RA 的查询或插件操作不授予这些权限。 |

### 如何选择修改入口

- 日常调整自己的说明、指令和已获授权的工具选择，用 `loom.self`。管理其他 Agent 时使用 `remote-agent` 的结构化 Action。当实际调用者是 Agent 时，RA 从 `update_agent`、`restore_agent` 和 `delete_agent` 的可操作目标中排除调用者自身。身份按部署与资源 ID 核对，OIS 不解释这些规则。维护者可通过 WebUI 调用 RA API。
- 维护者为已有脚本或文件操作显式启用并单独授权 `ra-home` 后，可读取和写回 `agents/release/agent.yaml` 等允许的路径。它是 RA 定义的受限文件视图，不列入项目工作区候选，也不自动装配为 Agent 的管理工具。在 [Workspace](ra-workspaces.md) 里修改项目中同名 YAML 只改变项目文件，不会触发 RA 配置更新。文件写权限不附带会话操作或 Run 控制。
- 四种入口都交给 RA 按真实主体、资源和实际字段差异校验。即使提交整份文件也要检查被删除或覆盖的字段。所有入口共享当前修订。一次修改选择一个入口提交一次，成功后其他入口直接读回同一结果，不再补写另一份。并发冲突先读新版本，禁止强行覆盖。

## 发布与调用

1. RA 在同一逻辑部署下用标准 SDK 登记获准的处理函数，无需额外注册流程。OIS 核对来源 `(channel, app, action)`、发布范围和绑定修订。调用入口可只发布 `call_agent`，只读入口可只发布查询成员。登记、发布和消费分别授权，任何名称或模板都没有内置管理权。OIS 不按 App 名、实例名或 Action 名增加专用分支。
2. OIS 校验实际调用身份与成员权限，向 RA 传递可验证的来源、调用主体、适用委托和请求关联。RA 再校验操作、目标及其归属、可见字段和允许授出的资源范围。不能确认主体或委托时拒绝对应操作。调用参数不得自报可信身份。创建、恢复和修改 Agent 均不能借模板、旧版本或另一入口授出额外权限。
3. 查询只返回获准的对象与字段。过滤条件和游标不能扩大范围。列表、预览、历史、事件、失败回执均不得泄露凭据。修改已有定义时核对资源修订，冲突时重新读取。回执按原调用返回。具体的去重与故障恢复见[架构约束](../architecture/host-events.md#ra-management)。

RA 的模型通过 `search_tools` 找到当前 Session 获准的操作。`remote-agent` 原名发布的 `get_agent` 对应模型调用名 `remote_agent_get_agent`。有多个候选时按[目标规则](ra-workspaces.md#ra-selection)指定 `target`，经 [Code Mode](code-mode.md) 调用。[受限委托](ois-access.md#delegation)必须保留原始权限边界。调用者不能用执行器的身份代替自己。其他客户端仍可按所用协议调用同一成员。OIS 不依赖 RA 的工具名映射，也不解释模型的工具选择。

### 联合部署与已验证范围

首次联合部署时，RA 发行脚本的 `--ra-management <策略文件>` 或 Compose 的 `LOOM_RA_MANAGEMENT` 同步生成两端配置。发布者显式列出 `caller_agents` 和 `actions`，按需指定目标、可读字段和允许修改的字段。RA 的 `--ra-home` 独立启用维护脚本的文件入口，使用独立凭据。重启沿用原配置。复用已有 OIS 时在两端分别授权。操作示例见 `wyw-ai/loom-remote-agent` 的 `deploy/README.md`。

**当前实现。** 有 Agent 发起调用时，RA 从 Run 确定主体，将部署、所有者和 Agent ID 放入原生调用的 `caller`。OIS 按[主体透传](ois-access.md#caller)核验并填写 `caller_peer`。目标 RA 还核对来源、消费身份、发起端点、调用者、资源和可见范围。Code Mode 脚本仅传业务参数。普通 HTTP 请求不携带这种证明，不能借受信端点的权限调用。

**统一身份目标。** 切换到 [`payload.invocation`](ois-access.md#actor-identity) 后，RA 依据调用者的受信绑定核验真实归属、委托与自身字段限制。代表他人操作也不能绕过自改限制。以下旧字段测试不代表新契约已通过。

`internal/ois/caller_test.go` 检查可信端点、默认拒绝、参数隔离与密钥分发。RA 的 `tests/deployment_e2e.py` 通过本地 OIS、OIC 和 Code Mode 验证按需发现、列举、读取、有限修改、新建后读回，以及主体和字段越权拒绝。两个使用独立 HOME 的 RA 进程共享 PostgreSQL 时，另一进程能读回修改和新建结果。联验还覆盖会话、Run 与事件的授权查询，以及拒绝未核准的插件内容、按摘要安装和按修订启用插件。更完整的场景见[跨仓验收](../goals/host-events.md#ra-management)。

## Action 清单

**目录与会话参数调整，待两端同步切换。** 目标沿用 28 个操作的分工。现行 `list_services` 改为 `list_capabilities`，独立保留项目查询 `list_workspaces`。`create_session` 及会话修改中的 `workspaces`、`services` 统一为 [RA 的 selection](https://github.com/wyw-ai/loom-remote-agent/blob/main/docs/spec/reference/oi-http-workspaces.md#app-selection)。不新增 Env 管理或兼容参数。

`?` 表示可选。以下是 App 的业务参数。可信身份、实例成员绑定修订、请求标识和幂等信息由调用上下文传递，不由模型填写。

### Agent 与入口（9）

| Action | 参数 | 行为 |
| --- | --- | --- |
| `list_agents` | `query?, cursor?, limit?` | 列出可见 Agent。 |
| `get_agent` | `agent_id, fields?` | 读取获准字段与当前修订。 |
| `create_agent` | `name, spec` | 在可授予的范围内创建 Agent。 |
| `update_agent` | `agent_id, patch, expected_revision` | 校验字段与资源修订，应用修改。 |
| `delete_agent` | `agent_id, expected_revision` | 核对删除权限与目标修订。 |
| `list_agent_revisions` | `agent_id, cursor?, limit?` | 查看可见的变更历史。 |
| `restore_agent` | `agent_id, revision, expected_revision` | 依当前权限重验指定历史版本，写入新修订。 |
| `preview_agent` | `agent_id, patch?` | 预览当前或拟修改的配置与可用能力，不写入。 |
| `call_agent` | 固定入口 `content, occasion_key?`，受限动态入口 `agent_id, content, occasion_key?` | 交给目标 Agent 接收，不指定 Session。 |

**固定入口。** 在 [`remote-agent.call_agent` 示例](ois-access.md#ra-entry)中，RA 为该发布绑定预先指定目标 Agent。调用方不能传入 `agent_id` 覆盖目标。若明确开放动态入口，RA 只接受该入口允许且该主体获准调用的目标。两种入口分别公布实际参数，不能靠省略参数切换模式。固定和动态两种 `call_agent` 都不接受 `session_id`。场合标识由 RA 解释。要向已知 Session 投递，用单独授权的 `send_message`。

### Session 与 Run（9）

| Action | 参数 | 行为 |
| --- | --- | --- |
| `list_sessions` | `agent_id, cursor?, limit?` | 列出指定 Agent 的可见 Session。 |
| `get_session` | `session_id` | 读取会话与修订。 |
| `create_session` | `agent_id, title?, selection?` | 按目标 Agent 范围建会话，区分继承默认值、显式空选和多选。 |
| `update_session` | `session_id, patch, expected_revision` | 修改可编辑设置，不能扩大 Agent 授权。 |
| `send_message` | `session_id, content` | 校验归属，向既有会话投递。 |
| `list_runs` | `session_id?, agent_id?, status?, cursor?` | 按可见范围查询运行记录。 |
| `get_run` | `run_id` | 读取运行状态与获准结果。 |
| `control_run` | `run_id, action, input?` | 按权限与当前状态提交控制请求。 |
| `list_events` | `agent_id?, session_id?, run_id?, cursor?, limit?` | 读取 RA 允许查看的事件，不授予 OIS 事件订阅权。 |

`call_agent` 可靠收件后返回 `delivery_id`，与 OI 的调用 ID 分开。收件成功后，须另有查询权限才能读取执行结果。控制请求的受理也不能当作运行已停止或完成。

### 目录与插件（10）

| Action | 参数 | 行为 |
| --- | --- | --- |
| `list_tools` | `query?, toolset?, cursor?` | 查询 RA 可见工具。 |
| `list_toolsets` | `query?, cursor?` | 查询 RA 工具集。 |
| `list_workspaces` | `agent_id?, query?` | 查询 RA 已接入的可见工作区。 |
| `list_capabilities` | `agent_id?, query?` | 查询 RA 可见实例、项目和获准操作，不修改 OIS 授权或会话选择。 |
| `list_models` | `query?` | 列出可用模型。 |
| `list_plugins` | `query?` | 查询 RA 插件。 |
| `get_plugin` | `instance_id` | 读取获准的插件实例信息。 |
| `install_plugin` | `package, version, source` | 按 RA 的安装许可从受信来源安装 RA 插件。 |
| `update_plugin` | `instance_id, patch, expected_revision` | 修改实例配置或启停状态，各操作单独授权。 |
| `refresh_catalog` | `instance_id?` | 要求 RA 更新目录，保留各 Run 的工具选择和已受理调用的绑定。 |

`refresh_catalog` 不授予权限，也不会向运行中的上下文注入新工具。当前 Agent 若需在本轮使用新增且已授权的能力，由 RA 的 `refresh_context({"scopes":["tools"]})` 重新核验，成功后从下一次模型请求生效。
