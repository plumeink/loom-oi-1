# loom-oi 项目规范

这里维护已交付的 beta 契约和后续目标。Service、官方 File Store 和 Windows 桌面截图已通过 Host A 的原件上传、取回和 Agent 读图验收。[Host A 验收记录](../reports/service-files/acceptance.md) · [Filesystem 与 Browser 分平台开发验证](../reports/oiapp-expansion/verification.md)

oi 的目标是让 Agent 调用不同机器上的受控能力。目前提供 HTTP API 与 MCP 接入，本版通过 MCP 验证完整流程，未来会加入更多消费方式。具体范围见[目标与范围](goals/beta.md)。

## 从哪里读起

| 阅读目的 | 入口 | 内容 |
| --- | --- | --- |
| 从空设备开始部署、管理和使用 | [独立部署与脚本、Compose 初始化](architecture/system.md#deployment) · [Windows 首次接入到 Browser 打开网页](goals/packages.md#windows) · [应用交付时序](architecture/system.md#distribution) | 独立 OI、可选组合部署和跨仓验收。待实现 |
| 配置设备和安装应用 | [内置 oic 与可选 Registry](reference/packages.md) · [Bundle](reference/packages.md#bundle) · [目标 CLI](reference/cli.md#target) | 本地与远程共用安装逻辑。待实现 |
| 让应用自己组合并维护 Service | [托管发布和 Metadata](reference/service.md#managed-publication) · [通用能力边界](principles/design.md) | 管理主体与可信来源、可选的能力契约、旧应用兼容。待实现 |
| 临时组合工具或发布可复用程序 | [Code Mode 契约与时序](reference/code-mode.md) · [验收](goals/host-events.md#code-mode-tests) | 官方 OIApp 的受限执行、版本管理、实例登记和 Service 发布。待实现 |
| 让已有服务和设备通过同一协议接入 OIS | [标准接入与 OIC SDK](reference/ois-access.md) · [宿主内部结构](architecture/host-events.md#access) · [双向验收](goals/host-events.md#sdk-tests) | 独立 OIC 托管 worker，RA 等服务在进程内登记能力。WS/WSS 与 Core 共用固定来源和授权规则。待实现 |
| OI 接入 Core 与应用协作 | [目标共识](../goal-shaping/current/host-events/design.md) · [验收](goals/host-events.md) · [目标架构与交互](architecture/host-events.md) | RA 原生接入、通道归属、独立订阅与 App 主动调用。[微信触发 Today Use 原有 Action](goals/host-events.md#wechat-today-use)为主验收。待实现 |
| 管理 Host 工作区并接入 RA | [本轮设计](../goal-shaping/current/service-management/design.md) · [Windows 工作区安装](goals/packages.md#windows-workspace) · [工作区与 Mac 双项目验收](goals/ra-workspaces.md) · [工作区契约](reference/ra-workspaces.md) | 从内置工作区与旧版聚合方式迁移到应用自主管理、托管发布和插件识别。待实现及联验 |
| 通过 OI 管理 Remote Agent | [目标共识](../goal-shaping/current/host-events/design.md#ra-management) · [授权与路由](architecture/host-events.md#ra-management) · [28 个可选 Action](reference/remote-agent.md) · [联验](goals/host-events.md#ra-management) | RA 内嵌 SDK 提供普通 App。已本地联验选定成员的发现、读写、主体授权与双副本读回 |
| 组合 Host 盘点、Service 管理和 Skill 读取 | [接口、配置与验收](goals/service-management.md) · [设计快照](../goal-shaping/archive/creator-workspace/2026-11-24-service-skills/design.md) | `loom-oi` 盘点 Host 能力并管理 Service，`skills` 读取目标机现有目录。既有接口通过本地集成测试，按授权组合的跨仓场景待联验 |
| 核对首版终端能力 | [beta 目标与范围](goals/beta.md) | 首版终端流程、两端交付、Done 和证据 |
| 开发 Filesystem 与 Browser | [扩展目标与完成判据](goals/oiapp-expansion.md) · [两个 App 的接口契约](reference/oiapps/README.md) | 25 个 Action、Schema、App 清单、部署示例与验收判据 |
| 开发或部署 Service 与 File Store | [发布与调用](reference/service.md) · [File Store 契约](reference/oiapps/file-store.md) · [目标与验收](goals/service.md) · [运行指南](../guides/service-files.md) | 固定来源组合、旧配置迁移、四项文件 Action、跨 Host 交接和 Agent 读图 |
| 统一术语与标识 | [概念模型](concepts/model.md) | OIS/OIC、Host、通道、App、Action、beta 初版 Tool/vMCP 及调用句柄，新发布模型见 Service 参考 |
| 判断改动是否符合产品取舍 | [设计原则](principles/design.md) | 职责解耦、固定绑定、轻量适配、取消与访问默认 |
| 理解模块如何配合 | [系统架构](architecture/system.md) | 调用链、进程边界、加载发现、持续执行和故障生命周期 |
| 开发、配置或接入具体接口 | 下列技术参考 | 当前字段、命令、协议和行为边界 |

初次阅读建议先看目标、概念和架构；修改某个模块时再进入对应参考。部署和首次运行直接看[运行指南](../guides/build-and-run.md)，切换访问方式看[配置示例](../guides/access-configuration.md)。

## 技术参考

| 文档 | 覆盖范围 |
| --- | --- |
| [现行 CLI](reference/cli.md#current) · [目标 CLI 草案](reference/cli.md#target) | 区分当前可执行的命令与待实现的接入、包管理、服务消费和故障诊断操作 |
| [包管理契约](reference/packages.md#actions) · [Bundle 示例](reference/packages.md#bundle) | 内置 [`oic` 管理入口](reference/packages.md#oic-management)、可选 Registry、分发来源、安装输入与恢复规则 |
| [OIS API](reference/ois-api.md) | 已有管理、REST、MCP 与 OIC 接入接口，以及扩展版图像结果的 HTTP/MCP 映射 |
| [OIS/OIC 配置](reference/configuration.md) | 启动配置、持久定义、HTTP/HTTPS、各范围 Token 与路径规则 |
| [App YAML 与 runtime](reference/app-runtime.md) | Action Schema、参数适配、runtime 和 worker 生命周期，以及扩展版 `content.v1` 的协商、预算与兼容规则 |
| [OIApp v2 事件扩展](reference/app-events.md) | 目标清单、纯事件 worker、应用端 SDK 示意与兼容协商。对照 [Service 事件成员](reference/service.md#event-members)和[事件到 Action 的绑定](architecture/host-events.md#action-binding) |
| [终端 Action](reference/terminal-actions.md) | Bash/PowerShell 的参数、结果、会话、TTY、输出预算、取消与回收 |
| [Filesystem 与 Browser](reference/oiapps/README.md) | 开发用输入输出、25 个 Action 的 YAML、主机配置、会话、失败回执和图像边界 |
| [目录与工程约定](reference/repository.md) | 主工程与独立 App 模块、构建交付、文档、运行产物及验证入口 |

技术参考中，beta 章节描述实际支持的范围，扩展版章节描述本分支的图像与 App 契约。beta 的多 runtime App 按已确认规则逐个初始化，每个 worker 的 ready 等待上限为 10 秒，不设整次 load 总共 10 秒的截止时间。

[App 目录](../../apps/README.md)列出构建和加载入口。Shell 在同一独立模块内提供 Linux Bash 和 Windows PowerShell 7 两个平台包。Computer Use 当前交付 Windows 交互桌面的 `screenshot`，通用桌面输入控制属于后续范围。

## 规范与证据的关系

`docs/spec/` 是后续维护的规范入口。[beta 共识](../goal-shaping/current/beta/design.md)和[首版验收规格](../goal-shaping/current/beta/acceptance.md)保留终端首版判据。Filesystem 与 Browser 的[封板共识](../goal-shaping/current/oiapp-expansion/design.md)与[发布验收清单](../goal-shaping/current/oiapp-expansion/acceptance.md)保留本轮目标及各平台应观察的行为。

首轮显式 HTTPS/Token 部署的 A01–A13 结果见[验收报告](../reports/beta/acceptance-report.md)；默认匿名模式及四种访问配置的后续结果见[独立访问验证](../reports/beta/access-verification.md)。这些文件保留当时的条件和结果。后续独立 App 重构、仓库外构建、既有 OIC 兼容及相关功能回归见[独立 App 验收](../reports/beta/app-independence.md)；验证状态以各报告的范围和时间为准。

历史取舍可分别查阅 [beta 首轮归档](../goal-shaping/archive/beta/2026-11-10-first-flow/design.md)和 [oiapp 扩展归档](../goal-shaping/archive/oiapp-expansion/2026-11-20-initial-scope/design.md)。原件传输与网页上传下载当时均在 Filesystem 与 Browser 扩展的交付范围之外。

Service 与 File Store 首版的[当前共识](../goal-shaping/current/service/design.md)、[封板设计快照](../goal-shaping/archive/service/2026-11-23-first-release/design.md)和[讨论记录](../goal-shaping/archive/service/2026-11-23-first-release/notes.md)保留原件传输与 Host A 验收的设计依据，实际通过范围见[视觉验收记录](../reports/service-files/acceptance.md)。
