# loom-oi 项目规范

以[概念](concepts/model.md)、[系统架构](architecture/system.md)和[调用与事件流](architecture/host-events.md)为开发入口。下表区分本仓代码与目标验收。源码和测试用例能说明实现范围，跨平台、跨仓和多副本测试须另核对实际结果。首版 beta 的交付记录仅覆盖当时场景。

**发布模型已定，待实施。** 目标按运行实例自动发布，按主体和实例成员授权，移除 Service 与 vMCP。[目标与验收](goals/service.md#instance-acceptance) · [实例发布契约](reference/service.md#instance-publication) · [项目绑定与双视图](reference/ra-workspaces.md#ra-selection)。当前 API、CLI、配置、SDK 示例或历史报告里的 Service 只说明切换前行为，不能作为新版接入或验收依据。

## 从哪里读起

| 阅读目的 | 入口 | 内容 |
| --- | --- | --- |
| OI 独立运行与受托设备邀请 | [验收](goals/packages.md#device-join) · [授权与交付](reference/packages.md#device-join) · [接入命令](reference/cli.md#device-join) | 可选的邀请权限与普通配对独立，消费方不参与本机实例的托管 |
| 本人没有搜索词时能否沿记忆想起旧事 | [只读取材](reference/work-data.md#spontaneous) · [授权对照](goals/work-data.md#spontaneous) | 沿用现有查询成员，区分回忆、取原件和对外表达的授权 |
| RA 的临时调查可以调用哪些工具 | [受限调查的目标和验收](reference/ois-access.md#context-scope) | 按真实委托限制读取、返回和失效后的再次调用。派生与接回由 RA 管理 |
| 让 Agent 管工作表、共写文稿和找回交付件 | [协作目标](../goal-shaping/current/work-data/design.md) · [五个 App 的 Action](reference/work-data.md#actions) · [配乐联验](goals/work-data.md#music) | `sql-use` 与 `obsidian` 的目标设计，以及和 Filesystem、File Store、memory-use 的分工。维护方另见[原件到期与恢复](reference/oiapps/file-store.md#retention) |
| 从空设备开始部署、管理和使用 | [独立部署与脚本、Compose 初始化](architecture/system.md#deployment) · [Windows 首次接入到 Browser 打开网页](goals/packages.md#windows) · [应用交付时序](architecture/system.md#distribution) | [发行脚本与 Compose](../../scripts/standalone)用于独立部署，组合部署另验 |
| 配置设备和安装应用 | [内置 oic 与可选 Registry](reference/packages.md) · [Bundle](reference/packages.md#bundle) · [接入与管理命令](reference/cli.md#target) | [本机和受权远程管理](../../internal/oic/management.go)与[可选分发源](../../internal/integration/registry_test.go) |
| 判断新应用和部署逻辑应放在哪个仓库 | [跨仓分工目标](reference/repository.md#跨仓分工目标) | 官方基础应用、通用集合与 DevOps 的职责。迁出前的源码位置见同页工程目录 |
| 让 App 自动发布，向不同调用者开放不同成员 | [实例发布与授权](reference/service.md#instance-publication) · [通用能力边界](principles/design.md) | 现行[托管发布](../../internal/ois/publications.go)待移除，保留[实例管理](../../internal/oic/instances.go)与来源核验 |
| 临时组合工具或发布可复用程序 | [Code Mode 契约与时序](reference/code-mode.md) · [验收](goals/host-events.md#code-mode-tests) | [执行器与程序版本](../../apps/code-mode/README.md)及[设备集成用例](../../internal/integration/code_mode_device_test.go) |
| 用程序学习怎样感知和操作 | [目标](../goal-shaping/current/host-events/design.md#continuous-program) · [设备端持续执行](reference/code-mode.md#continuous-program) · [首次玩魔兽世界](goals/host-events.md#continuous-program) | 待实现与联验。固定修订、局部组合、只读对照、授权激活与停手。不要求逐帧远程调用 |
| Code Mode 与 computer-use 同机或跨机协作 | [目标](../goal-shaping/current/host-events/design.md#local-routing) · [路径与异步上报](architecture/host-events.md#local-routing) · [授权](reference/ois-access.md#execution-grant) · [联验](goals/host-events.md#placement-trial) | 待实现与实测。区分[原包可以获得的优化](reference/app-events.md#transport)和[持续运行控制](reference/code-mode.md#program-control) |
| 群聊由谁接收、何时交办 | [Agent 群聊验收](goals/host-events.md#agent-chat) · [规则接管与补读](reference/rule-engine.md#chat-participation) | 默认由 RA Chat 插件决定是否参与，按接收身份和群选择唯一外部接管方。 |
| 按条件等待消息并交给 Agent | [目标](../goal-shaping/current/host-events/design.md#rule-engine) · [Chat 11 项](https://github.com/wyw-ai/loom-chat/blob/main/docs/spec/reference/actions.md#actions) · [规则引擎 6 项](reference/rule-engine.md#actions) · [等 Hansion 回复](goals/host-events.md#hansion-reply) | 目标契约，待联验。Code Mode [取证与受限推理](reference/rule-engine.md#evidence)、[跨 Host 接手续办](reference/rule-engine.md#handoff) |
| 让已有服务和设备通过同一协议接入 OIS | [标准接入与 OIC SDK](reference/ois-access.md) · [宿主内部结构](architecture/host-events.md#access) · [双向验收](goals/host-events.md#sdk-tests) | [Go SDK 的 WS/WSS 接入](../../sdk/oic/README.md)和 [Rust SDK 的 Core 传输](../../sdk/rust/README.md) |
| 工作 Agent 持续观察和操作电脑，途中调整委托 | [控制与回执](architecture/host-events.md#bounded-control) · [MC 盖桥、改口与断连验收](goals/host-events.md#bounded-control) | 多方观察、同一资源独占输入、控制交接和[只读规则脚本](reference/rule-engine.md#handler)的目标边界。现有[调用取消](reference/ois-api.md)只涉及原请求 |
| OI 接入 Core 与应用协作 | [目标共识](../goal-shaping/current/host-events/design.md) · [验收](goals/host-events.md) · [目标架构与交互](architecture/host-events.md) | [主机间事件用例](../../internal/integration/events_test.go)覆盖协议。[微信触发 Today Use 原有 Action](goals/host-events.md#wechat-today-use)须单独核对真实应用。 |
| 管理 Host 工作区并接入 RA | [本轮设计](../goal-shaping/current/service-management/design.md) · [Windows 工作区安装](goals/packages.md#windows-workspace) · [工作区与 Mac 双项目验收](goals/ra-workspaces.md) · [工作区契约](reference/ra-workspaces.md) · [环境入口和实际材料](reference/ra-workspaces.md#environment) | [Bundle 集成用例](../../internal/integration/managed_workspace_test.go)覆盖应用管理和托管发布。RA 的选择与刷新另验 |
| 两台 Host 各有同名工作区和 Browser，如何辨认实际来源 | [消费目录字段](reference/ois-api.md#consumer-source) · [RA 选择与调用](reference/ra-workspaces.md#ra-selection) · [双 Host 联验](goals/ra-workspaces.md#environment-targets) | OIS 逐成员提供固定来源。RA 负责模型工具名与目标选择，交叉操作按实际回执验证 |
| One 如何在没有手选目录时发现资料 | [当前事项与目录发现](reference/ra-workspaces.md#matter-view) · [同名项目和撤权验收](goals/ra-workspaces.md#environment) | OI 提供已授权的目录与原件操作。动态上下文和跨 Session 选择由接入方联验 |
| 让 Agent 直接使用共享或独立目录 | [目录策略与调用示例](reference/workspace-directories.md) · [目录验收](goals/ra-workspaces.md#directory-acceptance) | 合并目标，待实现。可信身份、按需分配、归档、可选 WebDAV 与一次性迁移 |
| 通过 OI 管理 Remote Agent | [目标共识](../goal-shaping/current/host-events/design.md#ra-management) · [授权与路由](architecture/host-events.md#ra-management) · [28 个可选 Action](reference/remote-agent.md) · [联验](goals/host-events.md#ra-management) | RA 内嵌 SDK 提供普通 App。已本地联验选定成员的发现、读写、主体授权与双副本读回 |
| 组合 Host 盘点、实例授权和 Skill 读取 | [接口、配置与验收](goals/service-management.md) · [设计快照](../goal-shaping/archive/creator-workspace/2026-11-24-service-skills/design.md) | `loom-oi` 盘点 Host 能力，Service 管理仅见于现行实现，`skills` 读取目标机现有目录。既有接口通过本地集成测试，按授权组合的跨仓场景待联验 |
| 核对首版终端能力 | [beta 目标与范围](goals/beta.md) | 首版终端流程、两端交付、Done 和证据 |
| 开发 Filesystem 与 Browser | [扩展目标与完成判据](goals/oiapp-expansion.md) · [两个 App 的接口契约](reference/oiapps/README.md) | 25 个 Action、Schema、App 清单、部署示例与验收判据 |
| 复查 Service 与 File Store 首版 | [切换前实现](reference/service.md#service-baseline) · [File Store 契约](reference/oiapps/file-store.md) · [目标与验收](goals/service.md) · [运行指南](../guides/service-files.md) | 固定来源组合、旧配置迁移、四项文件 Action、跨 Host 交接和 Agent 读图 |
| 统一术语与标识 | [概念模型](concepts/model.md) | OIS/OIC、Host、通道、App、Action、beta 初版 Tool/vMCP 及调用句柄，新发布模型按实例核权 |
| 判断改动是否符合产品取舍 | [设计原则](principles/design.md) | 职责解耦、固定绑定、轻量适配、取消与访问默认 |
| 理解模块如何配合 | [系统架构](architecture/system.md) | 调用链、进程边界、加载发现、持续执行和故障生命周期 |
| 开发、配置或接入具体接口 | 下列技术参考 | 当前字段、命令、协议和行为边界 |

初次阅读建议先看目标、概念和架构；修改某个模块时再进入对应参考。首次安装看[发行脚本与 Compose](../../README.md#从源码开始)，复查终端示例看[运行指南](../guides/build-and-run.md)，切换访问方式看[配置示例](../guides/access-configuration.md)。

## 技术参考

| 文档 | 覆盖范围 |
| --- | --- |
| [现行 CLI](reference/cli.md#current) · [OIC 与 OIS 命令](reference/cli.md#target) | 本机生命周期、配对、包与实例管理、服务消费和诊断 |
| [包管理契约](reference/packages.md#actions) · [Bundle 示例](reference/packages.md#bundle) | 内置 [`oic` 管理入口](reference/packages.md#oic-management)、可选 Registry、分发来源、安装输入与恢复规则 |
| [OIS API](reference/ois-api.md) | 已有管理、REST、MCP 与 OIC 接入接口，以及扩展版图像结果的 HTTP/MCP 映射 |
| [OIS/OIC 配置](reference/configuration.md) | 启动配置、持久定义、HTTP/HTTPS、各范围 Token 与路径规则 |
| [App YAML 与 runtime](reference/app-runtime.md) | Action Schema、参数适配、runtime 和 worker 生命周期，以及扩展版 `content.v1` 的协商、预算与兼容规则 |
| [OIApp v2 事件扩展](reference/app-events.md) | 目标清单、纯事件 worker、应用端 SDK 示意与兼容协商。对照 [事件成员授权](reference/service.md#instance-publication)和[事件到 Action 的绑定](architecture/host-events.md#action-binding) |
| [终端 Action](reference/terminal-actions.md) | Bash/PowerShell 的参数、结果、会话、TTY、输出预算、取消与回收 |
| [Filesystem 与 Browser](reference/oiapps/README.md) | 开发用输入输出、25 个 Action 的 YAML、主机配置、会话、失败回执和图像边界 |
| [目录与工程约定](reference/repository.md) | 主工程与独立 App 模块、构建交付、文档、运行产物及验证入口 |

技术参考按协议和模块维护。例子中的主机与凭据名只用于说明绑定，部署前须按实际授权配置。多 runtime 初始化和 worker 的 ready 超时见[运行时协议](reference/app-runtime.md)。

[App 目录](../../apps/README.md)列出构建和加载入口。Shell 在同一独立模块内提供 Linux/macOS Bash 和 Windows PowerShell 7 的平台包。Computer Use 当前交付 Windows 交互桌面的 `screenshot`，通用桌面输入控制属于后续范围。

## 规范与证据的关系

`docs/spec/` 是后续维护的规范入口。[beta 共识](../goal-shaping/current/beta/design.md)和[首版验收规格](../goal-shaping/current/beta/acceptance.md)保留终端首版判据。Filesystem 与 Browser 的[封板共识](../goal-shaping/current/oiapp-expansion/design.md)与[发布验收清单](../goal-shaping/current/oiapp-expansion/acceptance.md)保留本轮目标及各平台应观察的行为。

首轮显式 HTTPS/Token 部署的 A01–A13 结果见[验收报告](../reports/beta/acceptance-report.md)；默认匿名模式及四种访问配置的后续结果见[独立访问验证](../reports/beta/access-verification.md)。这些文件保留当时的条件和结果。后续独立 App 重构、仓库外构建、既有 OIC 兼容及相关功能回归见[独立 App 验收](../reports/beta/app-independence.md)；验证状态以各报告的范围和时间为准。

历史取舍可分别查阅 [beta 首轮归档](../goal-shaping/archive/beta/2026-11-10-first-flow/design.md)和 [oiapp 扩展归档](../goal-shaping/archive/oiapp-expansion/2026-11-20-initial-scope/design.md)。原件传输与网页上传下载当时均在 Filesystem 与 Browser 扩展的交付范围之外。

Service 与 File Store 首版的[原设计](../goal-shaping/current/service/design.md)、[封板设计快照](../goal-shaping/archive/service/2026-11-23-first-release/design.md)和[讨论记录](../goal-shaping/archive/service/2026-11-23-first-release/notes.md)保留原件传输与 Host A 验收的设计依据，实际通过范围见[视觉验收记录](../reports/service-files/acceptance.md)。
