# OI 独立部署、设备管理与应用交付

## 从空白设备到第一次使用

**已确认目标，待实施。** [已有集成覆盖](../../../../internal/integration/device_management_test.go)针对旧发布实现。目标见[按实例自动发布](../../../spec/reference/service.md#instance-publication)。OI 可用脚本或 Compose 独立部署。RA 可复用同一发行物，停止 RA 后其他已获权客户端仍能使用 OI。

- 设备持有人安装 OIC、填写 OIS 地址，配对时确认设备及远程管理范围。独立 OIC 在进程内提供 `oic` 管理 App，本机 CLI 和远程 Action 共用宿主的配置、安装、实例与应用源管理逻辑。获准的管理者可以从远端装上第一个应用。仅允许连接的设备仍能在本地配置和修复。
- 空设备无需预装其他 App 或填写 Registry。可先从本地交付目录或受信 HTTPS 地址安装。需要搜索和版本分发时再安装 Registry，或接入现有源；发行方可选用 File Store 保存产物。连接 OIS 不改变设备信任的源。
- 安装计划列明实际来源、版本、目标、实例、拟发布成员和使用范围。已有授权覆盖就自动执行；有权者可合并确认缺项。每一方仍按自己的权限生效，变化超出计划时暂停对应步骤。
- App 实例登记后按策略自动发布 Action 和 Event。OIS 按消费身份和资源范围核验，调用方不再创建、申请或编辑 Service。
- Bundle 是可选的安装清单，可随完整目录交付或经应用源发布。它声明安装输入、包和初始化实例；业务定义由运行中的应用维护。重装和升级尊重后续变更。

验收从 `canfuu-windows` 首次接入开始。Agent 远程安装 Browser，经获准发布并刷新工具，在原对话中打开 GitHub。成功依据是目标设备上浏览器真实打开的页面。另验不运行 RA 的独立路径。[部署和组成](../../../spec/architecture/system.md#deployment) · [跨仓验收](../../../spec/goals/packages.md#windows) · [管理契约](../../../spec/reference/packages.md) · [CLI](../../../spec/reference/cli.md#target)

## 工作区管理与按项目执行

存量内置工作区管理和按 Host 聚合的部署迁移时，须核验项目身份、选择和授权。新安装直接采用 Bundle 和实例自动发布。[存量协议与迁移](../../../spec/reference/ra-workspaces.md#legacy)

- 官方 Workspace Bundle 准备 `workspace`、`filesystem`、`shell`、`skills` 四个包，只初始化管理实例。首次配置明确后，管理实例自行创建默认项目。也可以单独安装管理应用，从零个项目开始。它通过独立管理 Action 列举、创建、修改、启停和删除工作区。停止最后一个项目后仍能管理。管理权单独授予，默认关闭。
- 管理 App 保存项目身份、名称、执行环境、所选 App 和期望状态。它解释各包适配契约，按项目申请具体实例和配置。OIC 核实资源范围并托管实例。停止保留定义，删除保留项目文件。
- 管理实例维护各项目到执行成员的绑定。实例完成登记后自动发布获准成员。OIS 核验发布主体、真实登记和授权，按修订维护，重连不重复发布。管理入口报告准备进度和失败原因。执行只面向获授权且可用的成员。离线时保留上次状态并标记失效。
- RA 从同一份 HTTP 目录识别管理、工作区执行与独立实例。用户在 RA 管理工作区，Agent 和 Session 可同时选多个工作区和独立实例。新 Session 继承当时默认值，也可显式不选。按工具目录修订固定来源，主动刷新从下一次模型请求生效，已经受理的调用仍按原绑定核对。
- RA 组合部署的本机 OIC 获准接入并安装 Workspace Bundle 后，按同一流程准备默认工作区。远端 Host 上的新增工作区随目录同步，RA 无须另行登记。用同一台 Mac 的两个项目验证独立读写、同名 Skill、同时选用、去重与权限变化。

[目标与范围](../../../spec/goals/ra-workspaces.md) · [管理 Action、实例与执行契约](../../../spec/reference/ra-workspaces.md) · [MAC-WS-01](../../../spec/goals/ra-workspaces.md#mac-ws-01)

从[项目成员的元数据](../../../spec/reference/ra-workspaces.md#environment)即可辨认工作区及其当前绑定。列出可查入口无需读取项目材料。One 根据过去的经历和当前事项决定是否进一步了解，RA 根据会话选择收窄入口，OI 对每一次实际操作复核调用权限和来源。

**收到邀请时不要求人手动关联资料。** 在已经获准的个人工作区内，One 可查询少量相关目录和题名，再由当前 Session 核实原件。两份同名资料允许来自不同项目。换话题、重建生活 Matter 的主 Session 或撤回权限时，已有引用只供定位，实际访问按本次来源和许可复核。见[目录发现与资料归属](../../../spec/reference/ra-workspaces.md#matter-view)。

### 同一个 Workspace 支持共享和按身份分配目录

**已确认的合并目标，待实现。** 官方 `workspace` 统一维护工作区定义和目录绑定。开发项目可以共享，日常办公可以每段对话独立，也可以让同一 Agent 或用户在不同会话中延续自己的文件。管理员选择目录策略和所需应用，使用者仍按原方式选择一个或多个工作区。每个项目保留自己的稳定身份与作用范围。

- **第一次使用就能工作。** Agent 选中“办公”后直接写入 `报告.md`。授权通过后按需分配，回到同一上下文能读取原件。查看工具列表不创建空目录。模型不填身份、分配键、宿主路径或凭据。
- **身份由调用链证明。** 按工作区分别解析可信主体。跨设备重连、RA 换副本不改变归属。缺少必要身份时明确提示调用方补齐，禁止改用共享根。文件、进程、Skill 和引用都要落实同一范围。
- **归档有明确意图。** 普通离开、换选或停用不归档。先说明影响，再由获准主体确认。保留原件和归档记录，重开使用新目录，旧请求和句柄不能落到新目录。
- **WebDAV 按需启用。** 可通过批准的映射在其他设备查看文件。未配置或提供方离线不阻断独立的本地读写。组合仓维护安装和迁移方案，统一使用官方包，不另发同名实现或会话存储 App。

[目录策略、绑定与 Agent 调用](../../../spec/reference/workspace-directories.md) · [跨会话验收](../../../spec/goals/ra-workspaces.md#directory-acceptance)

## 组合管理工具与 Skill 读取权限

人和 Agent 按凭据和真实来源获得实例能力。盘点、修改权限、读取 Skill 和管理其他程序分别授权。取消 Creator 的特殊身份，原有名称、模板、凭据名不授予额外能力。

### 如何使用 Host 能力

获权调用方查询 Host、实例和 Action。按操作核验来源和权限。只需要共同使用多个能力时，在消费端选择即可。要提供组合逻辑时由实际 App 或 Code Mode 维护。

### Agent 怎样读取已有 Skill

`skills` 在文件所在 Host 运行。部署方通过 `app_config.skills` 管理可读根及产品标记。默认覆盖项目与用户主目录中的 `.agents/skills`、`.codex/skills`。`list_skills` 默认列出全部获准根的名称、简介、来源和引用，`product=codex` 只查两个 Codex 专属根。同名包各有引用。`read_skill(ref)` 读出所选包的 `SKILL.md` 及可读材料路径，`read_skill(ref, resource)` 读取指定材料。每次读取都在获授包范围内核验来源与文件位置。

### 如何验证管理边界

用两个普通 Agent 分别获得授权。甲可在指定范围内管理权限，乙只获准在目标实例截图、看图及读取指定 Skill。乙不能凭执行权修改授权。甲收回读取权限后，乙的旧引用也不能读取。

管理 Remote Agent 的能力由 RA 通过标准协议另行提供。Agent 只改自己时使用 RA 内置工具，不需要本节的管理能力。[接入共识](../host-events/design.md#ra-management) · [实例权限与 Skill 接口及验收](../../../spec/goals/service-management.md) · [历史快照](../../archive/creator-workspace/2026-11-24-service-skills/design.md)
