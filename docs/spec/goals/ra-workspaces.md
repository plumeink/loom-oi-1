# 工作区管理与 Remote Agent 接入

**工作区目标与验收。** [托管工作区测试](../../../internal/integration/managed_workspace_test.go)覆盖 OI 侧路径。RA 选择和 Mac 双项目隔离按下文联验。 官方 Workspace OIApp 使用通用的包、实例和托管发布接口独立提供工作区。用户在 RA 的「工作区管理」里选择 Host、执行环境和 App，创建后即可在获授权的 Agent 和 Session 中选择工作区。后续变更自动同步，无需登记第二份配置，也无需手工拼装 Service。[工作区管理与执行契约](../reference/ra-workspaces.md) · [包与 Bundle 验收](packages.md) · [工作区设计](../../goal-shaping/current/service-management/design.md)

## 能力边界

1. **由官方 `workspace` OIApp 管理项目。** 安装官方 Bundle 的 Host 默认启用一个 `workspace-manager` 实例。它管理本机项目定义、期望状态、所选 App、实例归属和成员组合，自动为自己申请管理 Service。没有工作区时，获授权的管理者也能创建首个项目。停用全部工作区后仍能恢复它们。管理权限默认关闭，与工作区执行权限分开授予。
2. **一台 Host 可有多个工作区，每个工作区独立对应一个聚合执行 Service。** 工作区 ID 不随显示名或工具别名变化。启停、重连和增减 App 沿用原身份。删除时释放该工作区实例并撤下发布，保留项目文件、其他工作区和共享安装包。同名重建得到新身份。
3. **包安装与实例管理分开。** OIC 包管理模块按 Bundle 安装包并初始化管理实例。管理者从已装、适配环境且获准使用的包中选择。缺包由获准主体补装。管理 App 解释适配声明，按项目向 OIC 的受限通用接口申请创建、配置、启停和释放实例。OIC 按授权托管实际实例并登记。同一份包可在多个项目中分别实例化。项目可只使用一部分 App，也能接入新 App。
4. **通用托管发布。** 管理 App 为每个项目自动申请聚合执行 Service。OIS 核对申请权限、稳定归属、实际登记和发布范围，幂等更新成员及可用状态，转发获准的元数据。OIS 和 OIC 核心无需理解工作区、项目目录配对、特定 Action 或 capability 名称。只有已就绪且获准发布的项目成员可以调用。管理和执行 Service 均可经 HTTP 目录发现，关闭 MCP 发布也能完成全链路。[接入 Core 后](../architecture/host-events.md#ownership)，RA 通过原生命令调用同一成员，保留 HTTP 客户端兼容。
5. **RA 汇总连接和选择。** RA 插件依据 Workspace 契约和可信发布来源，在获授权的 OIS 目录识别管理入口与执行 Service。跨 Host、跨 OIS 展示空、准备中、部分可用、已停止、离线和失败状态，指出需要处理的 App。失联时保留最后状态并标注过期，恢复后重新核对。Agent 和 Session 可同时选择多个工作区和普通 Service，无强制主工作区。停用工作区插件或撤权不会从普通 Service 入口重新获得能力。[继承、去重、工具命名与刷新](../reference/ra-workspaces.md#ra-selection)
6. **本机与远端走同一条链路。** RA 标准安装随装独立 OIC 和官方 Bundle，首次获准接入后由管理实例自动准备默认工作区。重复启动不重复创建，用户明确修改、停用或删除后保留决定。远端 Host 上已发布的管理入口及工作区也能自动发现。用户无须为每个项目再配一次 OIS 或 RA。容器、目录和进程的真实访问边界由 Host 执行环境落实。

## 当前基础与兼容

当前 OI 已支持 HTTP 配对、受限目录和固定来源检查。启用 `workspace_manager` 的 Host 由 OIC 内置管理 App，OIS 按专用逻辑维护管理和逐项目执行 Service。旧 Host 可按根目录组合文件、终端和可选 Skills，在同一托管 Service 中通过 `workspace_ref` 区分项目。迁移须保留两种模式下可核验的项目绑定、授权、初始化记录、使用中的选择和可追溯回执，以及已有普通 Service。[旧协议与迁移](../reference/ra-workspaces.md#legacy) · [原有 Service 规范](../reference/service.md) · [Host A 历史验收](../../reports/service-files/acceptance.md)

现有官方发行说明覆盖 Linux 与 Windows。本轮还须提供能在目标 Mac 原生安装和加载的 OIC、管理 App 及三个基础 App，Shell 可运行 Bash。Mac 验收使用真实项目、文件、Skill 包和进程。[Filesystem](../../../apps/filesystem/README.md) · [Shell](../../../apps/shell/README.md) · [Skills](../../../apps/skills/README.md)

<a id="bundle-workspace"></a>

## Windows 工作区的归属与恢复验收

先执行[Windows 的可选工作区安装](packages.md#windows-workspace)。使用[官方 Bundle](../reference/ra-workspaces.md#bootstrap)创建 `canfuu-windows`，项目根为 `F:/Loom`。在同一台设备与同一份授权目录上继续核对以下场景。

| 操作 | 必须核对的结果 |
| --- | --- |
| 对照安装记录、项目定义、OIC 实例和 OIS 发布记录 | 安装四个包，安装计划只初始化一个管理实例。三个项目实例均由它申请并归属同一项目。管理 Service 不含项目执行成员，聚合执行 Service 也不含管理 Action。 |
| 让一个项目实例登记成功，但暂时拒绝它的成员发布，随后恢复授权 | 管理端能区分实例已就绪和成员尚不可用。该成员获准后更新原执行 Service，RA 同步即可使用，不需要重新安装、建项目或手工配 Service。 |
| 重复安装、改名后升级、停用后重启，最后删除项目再安装同一 Bundle | 每一步均保留管理实例和初始化记录。没有重复实例或 Service，名称不回退，停用后不自启，删除后不复活。保留项目文件及独立管理入口。 |
| 用无权管理这些实例的通用管理入口尝试改配、释放或覆盖托管发布，再给普通 Service 添加同名 capability | 越权管理被拒，已核准的归属与发布不变。RA 不能凭元数据授予管理权或把普通 Service 当作该项目。 |
| 分别从已有内置管理模式和旧 Host 聚合模式升级 | 已确认的原项目仍可从原 Session 使用，同一项目只迁移一次。被删默认项目不重建。无法证明归属时提示待确认，执行权不能升级成管理权。 |

<a id="mac-ws-01"></a>

## 跨仓验收 MAC-WS-01 · 同一台 Mac 上两个项目

| 操作 | 必须核对的结果 |
| --- | --- |
| 在 Mac `mac-a` 配对 OIC，预装四包并只启用管理实例，关闭 MCP 发布。通过 RA 的工作区管理分别为 `loom-one` 和 `loom-oi` 选择 Filesystem、Shell、Skills | 空项目列表也能发现管理 Service。建立两个不同的工作区 ID、两个独立执行 Service。两个项目复用包且实例和根各自独立。重复同步、重连后身份和数量不变。 |
| 同一 Agent 的 S-A 选 `loom-one`，S-B 选 `loom-oi` | 用各自 Shell 分别执行 `printf 'ONE-A\n' > result.txt` 和 `printf 'OI-B\n' > result.txt`。两次写入完成后，从 S-B 再从 S-A 用文件工具读取 `result.txt`。 |
| 客户端重连后再次读回，并比对 RA ToolCall、OI 回执和两个实际目录 | 两轮依次得到 `OI-B\n` 和 `ONE-A\n`，均以一个 LF 结尾。六次调用各有 `call_id`，落到同一 Host。每个项目的写读在该项目的执行 Service 内完成，来源与实际目录一致。 |
| 两个项目分别放入 `.agents/skills/workspace-check/SKILL.md`，正文含 `ONE-SKILL-A`、`OI-SKILL-B`。同一 Mac 执行账户的获授用户根另有 `shared-check` | 两边各自列举到本项目包和共享包，读取各自的项目引用得到正确标记。S-B 使用 S-A 的项目引用、分页游标或终端句柄时被拒。 |
| S-C 同时选择两个工作区和两个普通 Service，分别调用两个普通 Service 各自独有的成员 | 无须选主工作区。两个工作区别名分别读回正确文件，两份普通 Service 的独有成员均能定位并调用。普通 Service 重复发布同实例、同动作、同范围且同权限的成员时只出现一个工作区工具，权限不同或实例不同的成员独立保留。 |

## 其他跨仓通过条件

| 场景 | 通过条件 |
| --- | --- |
| 首次安装与恢复 | 本机默认工作区自动就绪。另一台空 Host 上能建立首个项目，停用最后一个仍能管理。只装一个兼容 App 也能发布，补装另一款包再选入后，当前会话符合授权和选择时可主动刷新使用，也可在下一 Run 装配。单个 App 故障可定位到具体实例，其他可用成员不受牵连。 |
| 授权与继承 | 仅执行者无法管理。验证全部获授权工作区（含后续新增）、仅指定项和禁用三种策略，普通 Service 默认手动选择，明确批准的安装计划可为发起会话选择对应成员。新 Session 继承创建时默认值，显式空集保持为空。修改默认值不追改旧选择。撤权后即使已有 Run 也不能发起新的越权调用。 |
| 多个 OIS 与冲突 | 同一 OIS 经两个地址接入时同一 Service 只登记一次，另一 OIS 的同名 Service 保持独立。别名冲突须明确解决，已有工具不被静默改名。托管发布与人工 Service 重名时保留人工定义，报告冲突。管理或执行插件停用、用途标识失效时不得回落为普通工具。 |
| 生命周期与旧会话 | Host 离线，已有选择保留并显示不可用，新 Session 不能新选。重新上线按固定身份恢复。增减 App、修改绑定或撤销权限后，旧 Run 不能改投其他实例。删除保留文件，同名同路径重建不能承接旧 Session。 |
| 故障与重试 | 重复提交同一次创建只生成一个工作区，过期修订不能覆盖他人更新。OIC 重启、OIS 重启和并发发现后不产生重复实例或 Service。管理操作回执丢失时可回查结果。普通执行结果未知时不自动重放。 |
