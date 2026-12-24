# 工作区管理、实例与托管发布

**工作区接入契约。** 新装使用[官方 Bundle](../../../scripts/workspace/bundle.yaml)，已有内置工作区和按 Host 聚合的部署见[存量协议与迁移](#legacy)。由官方 `workspace` OIApp 决定项目如何组织，OIC 和 OIS 分别提供通用的实例管理和托管发布。Remote Agent（RA）按同一份授权目录维护 Agent 和 Session 的选择。[目标与 MAC-WS-01](../goals/ra-workspaces.md#mac-ws-01) · [包和 Bundle](packages.md) · [连接与配对协议](ois-api.md#消费者连接和配对)

[接入 Core 的目标路径](../architecture/host-events.md#ownership)保留 HTTP 发现和配对。RA 内嵌 [OIC SDK](ois-access.md)，复用本进程 Core，经目标 OIS 的 Redis 传递原生命令与回执，管理和执行成员均须遵守相同的绑定、授权和结果核验规则。不能同时用 HTTP 再执行一遍。

**目录合并。** [共享和按身份分配目录](workspace-directories.md)沿用本页的管理入口、项目身份、目标别名和执行 Service。官方 [Workspace 1.1 清单](../../../apps/workspace/app.yaml)支持 `directory_policy` 和 `webdav`。独立目录只向声明并在启动时确认支持 `loom.directory.v1` 的成员开放。

## 哪些记录由谁维护

| 对象 | 维护者 | 身份与职责 |
| --- | --- | --- |
| Host 与 Channel | 部署方、OIS 和 OIC | OIS 核验通道凭据和预期 Host。Host 可有多个工作区。改变连接地址不能改变 OIS 身份或接管另一个 Host。 |
| 工作区定义与项目成员 | Host 上的官方 `workspace` OIApp | 默认管理实例 `workspace-manager` 持久保存 `workspace_id`、名称、环境、目录策略、可选 WebDAV 配置引用、所选 App、成员与实例的映射、配置修订和期望启停状态。改名、重启或增减 App 不改变工作区 ID。 |
| 主体与活动目录 | 官方 `workspace` OIApp | 保存主体绑定、相对位置、状态、修订及归档回执。主体与工作区可多对多，每个组合至多一个活动目录。与 OIS 的 Service 绑定分开维护。 |
| 安装内容 | 独立 OIC | 本机 CLI 与内置 `oic` 管理 App 共用宿主实现。解析本地、可信 URL 或可选 Registry 来源，按 Bundle 安装包并初始化指定实例。记录安装结果，不维护项目定义。 |
| App 实例与 worker | OIC | 按包和版本托管实例，核验管理主体、允许的操作与资源范围。实例 ID 对应独立配置和运行状态。同一包可创建多个实例，实例重启不改变逻辑身份，运行进程与句柄可失效。 |
| Service、访问范围与绑定修订 | OIS | 按获准的托管申请核对真实来源、访问范围与修订，维护发布和可用性，保留调用来源与回执。管理入口与执行入口的用途由 Workspace 契约定义。 |
| 连接、目标别名、选择与 Run | RA | 用 OIS 持久 `instance_id` 限定工作区和 Service 身份。展示名称、目标别名和地址均不充当跨系统主键。RA 不保存第二份可独立修改的工作区定义。 |

管理 App 选择实例、组合项目成员并申请发布。OIC 确认实际运行的实例，OIS 决定获准发布和调用的成员。配置修订用于发现并发修改，绑定修订用于验证本次调用是否仍指向预期目标。名称、展示标签等变更无需替换实例。相同路径上的新工作区也必须拥有独立身份。

## 工作区管理入口

[内置 `oic` 管理 App](packages.md#oic-management) 管本机包、配置和获准实例。下文管理 App 指独立的 `workspace` OIApp，负责项目及其成员。两份管理 Service 各自授权。仅获准安装包不能改工作区，管理工作区也不附带安装或改宿主配置的权限。

管理实例就绪并经 OIC 登记后，自动为自己的管理 Action 申请一份托管 Service。OIS 确认发布前只能报告准备中或失败。RA 用 `GET /api/v1/consumer/services` 找到有权访问的管理入口，再调用其管理 Action。HTTP 客户端使用 `POST /api/v1/exec`，接入 Core 的 RA 发送定向命令。无需 RA 直接访问 OIC、查询管理后台或先创建项目 Service。新 Host 的项目列表可以为空。最后一个工作区被停止或删除时，管理入口仍保留。

下表约定管理 Action 名、输入语义与可核对的结果。它们属于同一个管理 Service。输入中的环境仅能引用该 Host 准许的目录或执行环境及其允许设置的选项。

| Action | 参数 | 效果和结果 |
| --- | --- | --- |
| `list_workspaces` | `cursor, limit` | 分页列出该管理入口下获准查看的全部工作区，含身份、名称、期望与实际状态、修订和关联执行 Service 的发布状态。首请求可省略游标。 |
| `get_workspace` | `workspace_id` | 返回一个工作区的定义、环境范围、目录策略、WebDAV 可用状态、所选包、实例与实际成员、失败原因、配置及绑定修订，区分已接受的意图和已经可用的能力。不返回其他主体的文件、目录名或凭据。 |
| `list_available_apps` | `environment` | 从 OIC 已安装包清单筛选适配该环境的包，给出支持的目录策略、适配条件、配置项和可发布能力。未安装的包由获准主体通过本机 CLI 或内置 `oic` 管理 App 补齐，重新查询后再选。 |
| `create_workspace` | `name, environment, apps, directory_policy?, webdav?` | 校验环境与包的授权及兼容性，省略目录策略时使用共享目录，WebDAV 默认关闭。持久分配工作区 ID，按所选包请求 OIC 创建实例并准备发布。返回 ID、配置修订和进度。 |
| `update_workspace` | `workspace_id, revision, changes` | 以当前配置修订为条件修改名称、环境、目录策略、外部映射或增减 App。修订不符时拒绝覆盖，返回可重新核对的状态。只重建受影响的绑定。变更根或主体范围时先核对受影响数据与权限，禁止隐式合并。 |
| `start_workspace` | `workspace_id` | 记录启动意图，复用有效实例，恢复缺少的实例并核对发布状态。已启动时可重复核对。 |
| `stop_workspace` | `workspace_id` | 停止接受新的执行调用，停止该工作区实例并归还资源。保留定义、执行 Service 归属和文件。再次启动沿用原身份。 |
| `delete_workspace` | `workspace_id` | 撤下该工作区执行入口并释放其独占实例，删除定义。保留项目文件、共享包及其他工作区。删除记录须足以拒绝旧绑定和识别重复请求。 |

- 工作区管理权默认关闭，管理员按管理入口单独授权。目录可见性、管理、工作区执行、普通 Service 消费、OIC 注册和包安装分别核对。具备项目 Shell、看到目录、能使用某个普通 Service 或拥有 RA 管理界面均不能代替 Host 的管理授权。WebUI 操作者使用本人的管理授权。Agent 须另获管理入口授权，并由 Session 启用后才能经搜索和 Code Mode 使用获授的管理 Action。仅有执行权时仍能从授权目录选择相应工作区。
- 调用方在管理请求的受信上下文中保留同一次操作的幂等键，管理 App 按调用方、操作和键关联处理结果。重交同键同参时返回原结果或进度，同键异参报告冲突。回执丢失时先按原请求或对象查询，不能靠名称猜测又创建一次。重试、并发调用和重连不得多开实例或重复发布。配置已保存与实例已就绪分别显示。
- 停止或删除一经受理，先阻止该工作区新增执行。尚未完成的进程回收要报告实际状态，不能提前宣称已停止。停止不删除文件，删除也不级联卸载共享包。仅退出 Session、取消选择或关闭 RA 插件均不改变 Host 上的期望状态。

<a id="bootstrap"></a>

## 从 Bundle 到第一个项目

在[构建产物目录](../../../apps/workspace/README.md)执行下面的命令。先用 `oic connect` 接入 OIS，确认本机根目录及项目名称。可追加 `--dry-run` 预览安装计划。

```sh
oic install ./workspace-bundle/bundle.yaml --set root=F:/Loom --set name=canfuu-windows --set apps=filesystem,shell,skills --set read_only=false
```

1. **安装。** 本机 CLI 和获准的内置 `oic` 管理 App 共用[宿主安装能力](packages.md#bundle)，从完整本地目录、可信 URL 或可选 Registry 安装 `workspace`、`filesystem`、`shell`、`skills` 四个包。该 Bundle 只初始化 `workspace-manager` 一个管理实例，传入已确认的首次创建参数。安装时不额外启动三份全局工具实例。
2. **初始化。** 管理实例自行准备管理 Service，核验 `F:/Loom` 属于本机允许的范围后，沿 `create_workspace` 的逻辑创建 `canfuu-windows`，记录初始化进度。由它申请三个项目实例和一份聚合执行 Service。只部署管理实例且没有默认项目参数时，管理入口可以先独立工作。
3. **续接。** 重复安装、升级和重启分别核对原安装记录、管理实例及其初始化记录。尚未完成时按原操作接续，不重复分配项目。首次创建完成后不再根据目录是否为空判断是否要新建。用户修改、停止或删除项目后，重装不会覆盖、启动或复活该项目。再次创建同名项目必须使用新身份。

## 包与实例怎样接入

1. 管理 App 使用 OIC 的受限通用接口查询已装包、创建和配置实例、启停、检查状态及释放。OIC 核对申请者的实例管理范围，拒绝越权操作。管理 App 不直接启动 worker，不改写其他 App 清单，不持有 OIS 全局管理令牌。通用实例管理入口不能接管、改配或释放该管理 App 拥有的实例。管理 App 自身和包管理操作不经项目执行 Service 暴露。
2. 兼容包按 Workspace 契约说明可适配的环境、配置映射和可发布 Action。管理 App 解释声明，匹配项目目录与执行身份，提交有效实例配置。OIC 按通用配置契约、Host 授权及资源边界核验，目标 App 再验证并报告实际可用成员。OIC 核心不解释工作区角色、项目目录匹配或特定 Action 名。新增兼容 App 无需在 RA、OIS 或 OIC 核心增加按包名判断的分支。
3. 同一包在 A、B 两个工作区分别创建实例，独立维护配置、进程、句柄和状态。管理 App 依据稳定的项目身份和实例记录恢复对应关系。OIC 通过现有通道登记实际实例、成员契约、执行范围标识和就绪状态。固定来源保留 `channel/app/action` 的语义，其中 `app` 对应稳定的实际实例 ID。从发现、发布、预期来源检查到回执均须能区分同包的两个实例。旧单实例来源继续可用。旧引用若匹配了多个实例则报告歧义，禁止按启动顺序选取。
4. 文件工具的相对路径、Shell 初始目录和项目 Skill 根须映射到同一有效目录。共享模式将项目根分别配置到 Filesystem 的 `root`、Shell 的 `default_cwd`、Skills 的 `workspace`。按身份分配时，每个成员都须执行[按调用约束目录](workspace-directories.md)的检查。不能只配置一个包含所有子目录的公共根。Shell 的起始目录本身不隔离进程，隔离承诺由执行环境落实。进程内 `cd` 不改变工作区定义。[Filesystem 固定根](oiapps/filesystem.md) · [Shell 进程和句柄](terminal-actions.md)
5. Filesystem、Shell、Skills 是随装的基础组合。工作区允许选择其子集或其他适配包，OIS 不用预置文件、终端或 Skills 的 Action 数量判断工作区身份。一个组件故障时，撤回受影响成员，保留仍有独立有效绑定的能力。配置不兼容、缺包、权限不足或 worker 退出时列明对象、原因及可重试状态。

## 一份目录中的两种托管 Service

静态的 [`service` 声明](service.md#service-declaration)适合发布单个实例的固定成员。工作区使用动态托管申请，管理实例为自己和每个项目分别提交[托管发布申请](service.md#managed-publication)，指明稳定的托管标识、期望成员及来源、访问范围与元数据。项目新增、改配、停用或删除时，由它对原托管记录发起更新或撤回。即使 RA 离线，管理实例也按保存的定义恢复项目和申请。OIS 核对申请主体的托管权限、来源登记、修订和发布边界，按托管身份幂等生效并回报结果。恢复同一登记只更新原记录。若目标 Service ID 已被占用，保留原配置并报告冲突。不得凭同名认领人工 Service，普通 `loom-oi.apply_service` 和 `delete_service` 也不能接管托管资源。

| Workspace 与 RA 插件约定的用途 | 目录中可核对的信息 | 消费方式 |
| --- | --- | --- |
| `loom.workspace.manager.v1` | 所属 Host、管理入口身份、可调用管理成员、可用性和诊断 | 用于查询和修改本机工作区，即便没有执行 Service 也能独立发现。管理 Action 不随工作区选择注入。 |
| `loom.workspace.v1` | 所属 Host、稳定工作区 ID、关联管理入口、名称、共享范围、可用性、绑定修订、实际成员及各自实例和执行范围 | 每个工作区一份聚合执行 Service。新 Session 根据获准且可用的条目选择，调用直接抵达对应实例。 |
| 普通 Service | 既有业务发布名、成员契约、固定来源和访问策略 | 沿用普通 Service 的授权和选用方式，可按已有规则跨 Host 组合。 |

管理实例提交 `metadata.capabilities` 等用途信息，OIS 在授权目录中转发获准的元数据。**元数据用于识别用途，不能证明实际来源、成员归属或授权。** OIS 和 OIC 核心不按特定 capability 值生成或识别工作区，不按工具名或目录拼接成员。RA 插件结合可核验的托管来源与用途契约识别管理和执行入口。两种工作区声明互斥。已知托管入口的声明丢失、冲突或版本无法识别时，插件暂停该入口并说明原因。普通 Service 自行附加同名声明不能取得托管身份或管理权。按 Host 托管的旧条目按[兼容规则](#legacy)处理。

下面是兼容既有消费端的目录节选。`workspace_id`、`manager_service` 等字段可由兼容层保留。为便于阅读省略了实际成员及受信绑定，不能仅凭示例中的标签派发调用。

```json
{
  "instance_id": "ois_example",
  "services": [
    {"id": "manager-a", "metadata": {"capabilities": ["loom.workspace.manager.v1"]}, "host": "mac-a", "ready": true},
    {"id": "project-a", "metadata": {"capabilities": ["loom.workspace.v1"]}, "host": "mac-a", "workspace_id": "ws_a", "manager_service": "manager-a", "name": "loom-one", "revision": "r3", "ready": true},
    {"id": "project-b", "metadata": {"capabilities": ["loom.workspace.v1"]}, "host": "mac-a", "workspace_id": "ws_b", "manager_service": "manager-a", "name": "loom-oi", "revision": "r1", "ready": true}
  ]
}
```

- 实际发布成员取工作区选定范围、OIC 已确认的实例能力和 OIS 允许发布范围的交集。可见成员再按消费身份过滤。一个工作区内部的成员发布名须唯一，冲突对相应成员报错，不允许后到覆盖先到。
- 目录查询、归档和开启新目录使用同一官方包提供的项目执行成员，分别按项目范围授权。管理动作不进入该 Service。目录发现只描述共享范围和可用成员，不列主体、物理路径或个人目录。不按 Session 新建 Service、别名或 Registry 包。
- 创建中、停止中、停用、无可用成员或发布失败时，管理目录仍可查看该工作区和原因，执行入口不可被新选。部分可用时仅发布可验证的可用成员。删除完成后撤下执行 Service，不能把旧 ID 转给新项目。
- Host 离线或管理 App 失联时，OIS 和 RA 保留有权查看的上次状态及时间，标为离线或过期。不能将查询失败解释成空清单，也不能把离线管理操作报告为成功。失去执行登记时停止派发。重连后核对实际登记并恢复原身份。消费目录读取失败时不覆盖最后一次完整目录，原授权已撤回时不得继续按缓存调用。

<a id="environment"></a>

## 从环境入口到实际材料

官方 Workspace 用已存在的托管执行 Service 发布工作区。OIS 通过[消费目录](ois-api.md#consumer-source)提供逐成员的 Host、App、Action 和可选的设备展示信息。RA 只根据获准且已选用的快照整理环境摘要和按需查询结果，无须额外取得管理权限。管理实例仅将 `capabilities`、`workspace_id`、`manager_service`、`alias`、`name`、`binding_revision`、`directory_policy` 以及按主体分配时的 `subject_kind` 放入发布元数据。物理路径只参与计算绑定摘要，个人身份、文件名、正文和 WebDAV 配置均留在 Host。RA 用工作区 ID 作为 `workspace_ref`，通过绑定修订区分执行来源。相同的绑定可以对应不同时间的内容。

调用方先在授权目录里找可用成员。仅查询发布信息不会触发任何项目 Action。若需要进一步核对，`directory_info` 查询目录状态且不分配目录，`list_directory`、`find_files` 和 `list_skills` 在对应成员获授时分别用于发现候选。它们是独立调用，按目录策略处理。读取文件、检索正文或加载 Skill 需调用相应成员，单独核验。查询结果不完整时不能认定某份材料不存在。

记忆中的关联只影响调用方要核对的问题。工作区不会因邀请内容、过去的经历或同名文件自动绑定到某个 Matter，OIS 不接收或解释 One 的偏好。

<a id="matter-view"></a>

### 当前事项与目录发现

**已有操作。** [Filesystem 契约](../../../apps/filesystem/app.yaml)的 `list_directory` 读取授权根内一层元数据。调用方可以按相对路径、页大小和游标缩小查询。保留实际来源和覆盖范围，截断、超时或目录变化均不能证明文件不存在。题名可能含敏感信息，接收端应先核实可见范围，再选择哪些题名交给模型。进一步读取正文或按内容搜索另走对应 Action。

**One 的接入。** 在已经配置的个人工作区内，One 用受限的目录查询为当前话题或个人回顾提供候选。本人获准的会话可以使用 One 的 `status(scope=environment, query=…)` 定向查找题名。这个工具由 One 组织查询，OI 只接收实际的目录操作。它不要求为每个 Matter 新建工作区，不会自动选择其他 Host 上的同名资源，也没有从 OIS 建立跨文件、记忆和场景的全文索引。

**跨 Session 要求。** 交接时保留待查问题、资料来源和允许复核的引用。RA 与 One 根据新 Session、受众和有效修订重新准备当前上下文。主 Session 关注整段生活的职责不会增加工具权限，也无需审批其他会话的日常读操作。绑定修订只能证明执行来源，正文是否更新需另查原件。对已过期的候选重新发现，禁止借旧引用切换到范围更大的 Service。[环境入口验收](../goals/ra-workspaces.md#environment)

<a id="ra-selection"></a>

## RA 选择、去重和 Run

[RA HOME 的文件视图](remote-agent.md)供显式启用的文件维护或脚本使用，不列入项目工作区候选，也不自动装配为 Agent 的管理工具。Workspace 中的同名 `agent.yaml` 只属于项目。Agent 调整自身用 RA 内置工具，管理 RA 选获授权的 `remote-agent` Service。


1. **只同步一次。** RA 的 OI 连接端按 OIS 的持久 `instance_id` 与 `service_id` 识别一份 Service。多个地址或多次发现不重复登记，权限仍以本次连接的实际消费身份为准。工作区管理、工作区执行和其他 Service 的用途互斥。内置 `oic` 管理入口独立授权，不作为工作区管理或执行入口。按可信来源和声明分发，不能按名称猜测。已识别的工作区入口若对应插件关闭、声明冲突或不支持其版本，则禁用并提示原因，不得降级为普通工具。普通 Service 的未知扩展声明不影响其已有成员调用。
2. **在获授范围内选择。** Agent 默认允许选择全部已接入且获授权的工作区（含以后新增），也可限制为指定集合或禁用。普通 Service 默认手动选择。明确要求安装后使用时，可按预授权或有权者合并确认的成员范围更新目标 Agent 的允许集合，只自动选入发起 Session，保留默认选择。管理权限另授，Agent 默认关闭管理能力，显式获授后还需在该 Session 启用。Agent 可在允许范围内设置多个默认工作区和多个默认普通 Service。Session 创建时未指定的集合继承当时默认值，显式空集表示不选。此后可在 Agent 获授范围内分别增减，修改时未提交的集合保持原值。默认值变化和新增项目不追改已有 Session。无需主工作区。已选项离线时保留选择并标记不可用，新 Session 不得借默认值选入失效项。
3. **先核对来源，再确定调用名。** 只有同一 OIS、Host、通道、App 实例、Action、实际执行范围且有效权限等价的重复发布才去重。普通 Service 与已选工作区重复时保留工作区入口。其余来源保留独立绑定和权限。RA 为工作区标准操作使用 `read_file` 等名称，为扩展操作使用稳定 App 标识和发布成员名，如 `browser_navigate`。同名且契约一致的操作可以共用一份模型签名，多个目标时用 `target` 明确指定 `host/alias`。只有一个明确目标且签名允许时可省略。目标冲突或契约不兼容时拒绝模糊调用。
4. **按 Run 装配。** 基础工具默认支持 direct 和 Code Mode，可调为仅 Code Mode。工作区扩展成员和普通 Service 默认通过 `search_tools` 查找后在 Code Mode 调用。原生声明、工具搜索、Lua 查询与调用、刷新及安装回执共用模型操作名和目标。RA 内部保留工具 ID 与真实来源，模型不能按内部 ID 调用。Run 启动时固定当次选择、成员、来源和绑定修订。授权整个工作区时自动包含其新增的获授成员，按成员授权时不扩大范围。普通目录同步不改写进行中的调用。撤权立即阻断后续派发。
   - 默认下个 Run 读取新选择。需要在当前 Run 使用已获准且已接入的变化时，由 RA 的 `refresh_context({"scopes":["tools"]})` 重新核验并刷新。成功后从同一 Run 的下一次 ModelCall 同步更新原生签名、搜索和 Lua 可选目标。旧调用与回执沿原绑定完成。刷新不授予权限、不替换同名来源、不改其他 Session。见[Windows Browser 联验](packages.md#browser)。
5. **逐次核验。** RA 把模型操作名和目标解析到已获授的 Service、成员、预期来源与绑定修订。外层 `target` 由 RA 调用层消费。原业务有 `target` 时，模型按签名把业务参数放入 `arguments`。例如 [Browser](oiapps/browser.md#元素定位与会话恢复) 的 `click` 用外层 `target` 选实例，`arguments.target` 仍指定页面控件。只有 `arguments` 内的完整业务对象交给原 Action。受限程序的子调用遵循[同一委托范围](code-mode.md)。OIS 核验调用方、访问授权、成员和实际绑定，OIC 复核目标实例与执行范围。项目约束由管理 App 在组合和更新成员时核实，执行 App 按其配置落实。失配时拒绝调用，不能换项目、换默认 OIS 或改用另一个 Service。用 `call_id`、原来源和工作区绑定关联 RA ToolCall 与回执。结果未知时仅在执行方明确支持查询或幂等重交时恢复，其他情况保留未知状态。
6. **句柄不能跨范围复用。** `exec_command` 返回的进程句柄属于原实例、工作区和执行身份。`write_stdin` 复核归属，进程退出或 worker 重启后报告原句柄已结束或失效。终端句柄、RA Session ID 和工作区 ID 相互独立。

## 通过 Workspace 读取 Skills

官方 Skills App 的每个实例绑定一个 `workspace` 和一个 `home`。它按 OIS 传入的可信身份核对允许的根。工作区执行沿用当前项目及可信目录绑定，项目根取该次有效根，模型无须传入文件根。普通 Service 仍按 `allowed_callers` 和可选的 `root_ids` 限制读取。[官方 Skills App](../../../apps/skills/README.md)

| 范围 | 在所选 Host 上解析 | 可见性 |
| --- | --- | --- |
| 项目 `workspace` | 本次有效目录的 `./.agents/skills`、`./.codex/skills` | 只查询当前目录获授的根。不同项目中的同名包各自保留。 |
| 用户 `home` | 当次工作区绑定的 OI 执行账户的 `~/.agents/skills`、`~/.codex/skills`，或显式配置的该账户主目录 | 同一执行账户、同一用户根且都获授时可跨项目看到同一份包。 |

默认 `.agents/skills` 的产品标记是 `shared`，`.codex/skills` 是 `codex`。显式配置 `roots` 会替换默认根清单，两个范围均以所选 Host 和工作区配置为准。项目目录缺失时跳过该根。执行端必须拒绝改指其他项目的绑定，RA 服务的工作目录和主目录不参与查找。

1. `list_skills({product?, limit?, cursor?})` 先返回名称、简述、范围、产品、`root_id`、`ref`，有后页时返回游标。省略 `product` 查询全部获授权根。模型据此选择包，列表只携带目录信息。
2. `read_skill({ref})` 按需返回当前 `SKILL.md` 全文与配套文件列表，`read_skill({ref, resource})` 读取其中一份包内文本。每次读取重新检查消费身份、允许的根、包与实际文件边界。包或文件被移除时返回找不到。
3. 现有固定实例的 `ref` 形如 `workspace-shared/包目录`，不同项目可以产生同样的字符串。进入工作区 Service 后，对外返回的 `ref` 和分页游标须携带或映射到原来的来源及 Workspace 绑定，执行端在读取或翻页时验证。调用方把 A 的项目引用交给 B 时须拒绝，即使两边存在同名包。切换 Workspace、绑定失效或分页 worker 重启后，重新从当前 Workspace 列举。两个项目各自列举到获授的同一 `home` 包时，分别使用本次返回的引用读取。

在双项目验收中，两个项目各放一个同名 `workspace-check`，各自正文含 `ONE-SKILL-A` 或 `OI-SKILL-B`，用户根放 `shared-check`。两边分别列举、打开对应项目包，再验证共享包和跨工作区引用的行为。[Mac 双项目验收](../goals/ra-workspaces.md#mac-ws-01)

## 本机 OIC 与 Mac 交付

RA 的标准安装器随装独立 OIC，复用已有本机 OIC 身份，核对指定 OIS 的通道与预期 Host。获准接入后复用[同一 Bundle 初始化流程](#bootstrap)，不另建项目或手配 Service。重复启动、RA 扩容或列表为空均不能重置用户的停用、删除决定。待配对、包未就绪或环境不支持时显示实际状态。容器内目录以 OIC 所在环境的可见挂载为准。

[构建脚本](../../../scripts/build-workspace.py)支持 `--os darwin`。构建成功后仍须在目标 Mac 上验证 OIC、管理 App 及三个基础 App 的原生运行，并在同一机器的两个项目验收文件、Bash 和 Skill 读取。[现有 OIC 命令](cli.md) · [MAC-WS-01 验收步骤](../goals/ra-workspaces.md#mac-ws-01)

<a id="legacy"></a>

## 存量协议与迁移

以下仅帮助识别存量部署和规划迁移。新装按上方 Bundle 路径接入。

- **现有接入。** `/.well-known/loom-oi` 提供 `loom-oi-connect.v1` 与持久实例 ID。HTTP 目录、配对授权和执行独立于 MCP 发布。OIS 可通过配对范围 `workspaces` 或专用 `workspaces.credential_env` 授予现有工作区访问权。OIC 仍使用设置了 `expected_host_id` 和 `credential_env` 的通道注册。[配置参考](configuration.md) · [现有 HTTP API](ois-api.md)
- **现有管理模式。** 配置 `workspace_manager` 后，OIC [内置加载管理 App](../../../internal/oic/managed.go)，在 [`workspaces.json`](../../../apps/workspace/app.go) 中保留初始化记录和项目定义。[旧包管理分支](../../../internal/oic/packages.go)只登记已解包的本地清单路径。新包由[通用安装器](../../../internal/oic/install.go)处理。OIS [按工作区专用逻辑发布](../../../internal/ois/workspace_publication.go)管理 Service 与逐项目执行 Service，并生成用途声明。迁移时复用已核验的管理实例、项目、初始化记录和发布身份，不能再以新装为由初始化一次。
- **旧版按 Host 组合。** 未启用管理 App 的 Host 可继续按 `app.code` 装载和恢复单个实例。官方 App 报告角色，OIC 核验固定目录，OIS 以已认证 Host、通道及根标识配对 `files`、`terminal` 和可选 `skills`，按 Host 维护 `ra-workspace-<host>` 一类托管 Service。一个 Service 的 `workspaces[]` 可包含多个 `workspace_ref`，各有 `host, channel, revision, members`。目录只提供有效项目，失联后撤回。该模式按固定的 9 个文件和终端工具，或加上 2 个 Skills 工具进行组合。[OIS 现有实现](../../../internal/ois/workspace.go) · [OIC 现有声明](../../../internal/oic/workspace.go)
- **现有派发。** 通过 `POST /api/v1/exec` 同时提交 `service, action, arguments, expected_source` 和 `workspace: {workspace_ref, revision}`。使用 `Loom-Expected-Instance` 核验 OIS。发布名与预期来源、项目或修订不符时拒绝派发。保留原有 `content.v1`、取消和回执语义。
- **迁移要求。** 升级时以旧 OIS 身份、原 Service、原项目引用及已验证的实际绑定建立到新工作区及执行 Service 的明确映射。一个旧项目最多迁移一次。原有使用权不得扩大为管理权。可确定的旧选择继续落在原项目，新旧目录并存时同一能力不重复登记。无法证明同一绑定的选择标为待确认，禁止按名字或目录相似度改投。旧 Run 和回执保留原身份，已失效的引用不得绑到新建项目。人工 Service、普通 HTTP、既有 MCP 和独立单实例 App 的用法保持兼容。
