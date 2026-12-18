# OI 独立部署、设备管理与应用交付

## 从空白设备到第一次使用

**已确认目标。** 设备管理与托管发布已有[集成覆盖](../../../../internal/integration/device_management_test.go)。真实设备与 RA 的联验另看下文。 OI 可以独立部署。人通过发行脚本安装或使用 Docker Compose 自动初始化。RA 可复用同一发行物组合部署；停止 RA 后 OIS、OIC 和应用仍能服务其他客户端。

- 设备持有人安装 OIC、填写 OIS 地址，配对时确认设备及远程管理范围。独立 OIC 在进程内提供 `oic` 管理 App，本机 CLI 和远程 Action 共用宿主的配置、安装、实例与应用源管理逻辑。获准的管理者可以从远端装上第一个应用。仅允许连接的设备仍能在本地配置和修复。
- 空设备无需预装其他 App 或填写 Registry。可先从本地交付目录或受信 HTTPS 地址安装。需要搜索和版本分发时再安装 Registry，或接入现有源；发行方可选用 File Store 保存产物。连接 OIS 不改变设备信任的源。
- 安装计划列明实际来源、版本、目标、实例、拟发布成员和使用范围。已有授权覆盖就自动执行；有权者可合并确认缺项。每一方仍按自己的权限生效，变化超出计划时暂停对应步骤。
- 普通应用可在清单中声明 Service，OIC 代为申请；管理应用也能动态申请。OIS 按受信主体、实际登记和发布授权维护固定来源，按消费授权给调用者可用成员。已有应用可以继续由获授权的调用方发布。
- Bundle 是可选的安装清单，可随完整目录交付或经应用源发布。它声明安装输入、包和初始化实例；业务定义由运行中的应用维护。重装和升级尊重后续变更。

验收从 `canfuu-windows` 首次接入开始。Agent 远程安装 Browser，经获准发布并刷新工具，在原对话中打开 GitHub。成功依据是目标设备上浏览器真实打开的页面。另验不运行 RA 的独立路径。[部署和组成](../../../spec/architecture/system.md#deployment) · [跨仓验收](../../../spec/goals/packages.md#windows) · [管理契约](../../../spec/reference/packages.md) · [CLI](../../../spec/reference/cli.md#target)

## 工作区管理与按项目执行

存量内置工作区管理和按 Host 聚合的部署迁移时，须核验项目身份、选择和授权。新安装直接采用 Bundle 和通用托管发布。[存量协议与迁移](../../../spec/reference/ra-workspaces.md#legacy)

- 官方 Workspace Bundle 准备 `workspace`、`filesystem`、`shell`、`skills` 四个包，只初始化管理实例。首次配置明确后，管理实例自行创建默认项目。也可以单独安装管理应用，从零个项目开始。它通过管理 Service 列举、创建、修改、启停和删除工作区。停止最后一个项目后仍能管理。管理权单独授予，默认关闭。
- 管理 App 保存项目身份、名称、执行环境、所选 App 和期望状态。它解释各包适配契约，按项目申请具体实例和配置。OIC 核实资源范围并托管实例。停止保留定义，删除保留项目文件。
- 管理实例选择成员并申请管理 Service 与每个项目的聚合执行 Service。OIS 核验发布主体、真实登记和授权，按修订维护，重连不重复发布。管理入口报告准备进度和失败原因。执行只面向获授权且可用的成员。离线时保留上次状态并标记失效。
- RA 从同一份 HTTP 目录识别管理、工作区执行与普通 Service。用户在 RA 管理工作区，Agent 和 Session 可同时选多个工作区和普通 Service。新 Session 继承当时默认值，也可显式不选。按工具目录修订固定来源，主动刷新从下一次模型请求生效，已经受理的调用仍按原绑定核对。
- RA 组合部署的本机 OIC 获准接入并安装 Workspace Bundle 后，按同一流程准备默认工作区。远端 Host 上的新增工作区随目录同步，RA 无须另行登记。用同一台 Mac 的两个项目验证独立读写、同名 Skill、同时选用、去重与权限变化。

[目标与范围](../../../spec/goals/ra-workspaces.md) · [管理 Action、实例与执行契约](../../../spec/reference/ra-workspaces.md) · [MAC-WS-01](../../../spec/goals/ra-workspaces.md#mac-ws-01)

从[执行 Service 的元数据](../../../spec/reference/ra-workspaces.md#environment)即可辨认工作区及其当前绑定。列出可查入口无需读取项目材料。One 根据过去的经历和当前事项决定是否进一步了解，RA 根据会话选择收窄入口，OI 对每一次实际操作复核调用权限和来源。

**收到邀请时不要求人手动关联资料。** 在已经获准的个人工作区内，One 可查询少量相关目录和题名，再由当前 Session 核实原件。两份同名资料允许来自不同项目。换话题、重建生活 Matter 的主 Session 或撤回权限时，已有引用只供定位，实际访问按本次来源和许可复核。见[目录发现与资料归属](../../../spec/reference/ra-workspaces.md#matter-view)。

### 同一个 Workspace 支持共享和按身份分配目录

**已确认的合并目标，待实现。** 官方 `workspace` 统一维护工作区定义和目录绑定。开发项目可以共享，日常办公可以每段对话独立，也可以让同一 Agent 或用户在不同会话中延续自己的文件。管理员选择目录策略和所需应用，使用者仍按原方式选择一个或多个工作区。每个工作区仍只有一份聚合执行 Service。

- **第一次使用就能工作。** Agent 选中“办公”后直接写入 `报告.md`。授权通过后按需分配，回到同一上下文能读取原件。查看工具列表不创建空目录。模型不填身份、分配键、宿主路径或凭据。
- **身份由调用链证明。** 按工作区分别解析可信主体。跨设备重连、RA 换副本不改变归属。缺少必要身份时明确提示调用方补齐，禁止改用共享根。文件、进程、Skill 和引用都要落实同一范围。
- **归档有明确意图。** 普通离开、换选或停用不归档。先说明影响，再由获准主体确认。保留原件和归档记录，重开使用新目录，旧请求和句柄不能落到新目录。
- **WebDAV 按需启用。** 可通过批准的映射在其他设备查看文件。未配置或提供方离线不阻断独立的本地读写。组合仓维护安装和迁移方案，统一使用官方包，不另发同名实现或会话存储 App。

[目录策略、绑定与 Agent 调用](../../../spec/reference/workspace-directories.md) · [跨会话验收](../../../spec/goals/ra-workspaces.md#directory-acceptance)

## 组合管理工具与 Skill 读取权限

人和 Agent 都可以按授权使用普通 Service。盘点、修改 Service、读取 Skill 和管理其他程序分别授权。取消 Creator 的特殊身份，原有名称、模板、凭据名不授予额外能力。保留明确配置的 Service、来源、调用身份和访问范围。

### 如何发布 Host 能力

部署方在持有管理凭据的 OIC 上加载 `loom-oi`，按需发布管理 Service。获授权的调用方用 `list_hosts`、`list_apps`、`list_actions` 找到在线 Host、已加载 App 及 Action 的固定来源。用 `list_services`、`get_service` 查询发布状态，用 `apply_service` 创建或完整更新定义，用 `delete_service` 删除获授的 Service。`app_config.loom-oi` 限定管理地址、凭据和操作者能接触的 Host、来源与 Service。通道和 App 加载由部署方维护。

OI Service 的成员将发布名固定到 `channel, app, action`。在已有 Host A 示例中，`capture_a` 对应 `computer-use.screenshot`，`view_on_a` 对应 `filesystem.view_image`。有权修改该 Service 的调用方可在保留现有成员的基础上，把同一 Host 的两个 Skill Action 加入 `workbench`。

### Agent 怎样读取已有 Skill

`skills` 在文件所在 Host 运行。部署方通过 `app_config.skills` 管理可读根及产品标记。默认覆盖项目与用户主目录中的 `.agents/skills`、`.codex/skills`。`list_skills` 默认列出全部获准根的名称、简介、来源和引用，`product=codex` 只查两个 Codex 专属根。同名包各有引用。`read_skill(ref)` 读出所选包的 `SKILL.md` 及可读材料路径，`read_skill(ref, resource)` 读取指定材料。每次读取都在获授包范围内核验来源与文件位置。

### 如何验证管理边界

用两个普通 Agent 分别获得授权。一个通过 `loom-oi` 为 `workbench` 添加 Skill 读取能力，另一个只用业务 Service 截图、读图和读取同名 Skill。后者不能由此管理 Service。配置见 [loom-oi](../../../../apps/loom-oi/README.md) 与 [skills](../../../../apps/skills/README.md)。

管理 Remote Agent 的能力由 RA 通过标准协议另行提供。Agent 只改自己时使用 RA 内置工具，不需要本节的任一管理 Service。[接入共识](../host-events/design.md#ra-management) · [Service 与 Skill 接口及验收](../../../spec/goals/service-management.md) · [历史快照](../../archive/creator-workspace/2026-11-24-service-skills/design.md)
