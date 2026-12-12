# 文档导航

oi 让 Agent 调用不同机器上的受控能力，目前支持 HTTP API 与 MCP 接入。本版通过 MCP 验证完整使用流程，未来会加入更多消费方式。

设备管理与应用交付为已确认目标，待实现。先看[独立部署](spec/architecture/system.md#deployment)与 [Windows 从首次接入到 Browser 打开网页](spec/goals/packages.md#windows)，再查[内置 oic 与可选 Registry](spec/reference/packages.md)、[Bundle 清单](spec/reference/packages.md#bundle) 和 [CLI 现状及草案](spec/reference/cli.md)。目标由 `workspace` App 管理项目并申请[通用托管发布](spec/reference/service.md#managed-publication)，RA 插件按已授权目录识别入口。[工作区目标与验收](spec/goals/ra-workspaces.md) · [接口与执行边界](spec/reference/ra-workspaces.md)

[OI 应用协作与 Core 接入目标](goal-shaping/current/host-events/design.md)已确认，待实现。[统一接入协议与 OIC SDK](spec/reference/ois-access.md)说明独立 OIC 和 RA 如何登记、调用与提供能力。可从[微信触发 Today Use 原有 Action](spec/goals/host-events.md#wechat-today-use)了解验收要求，或直接看[组件与数据流](spec/architecture/host-events.md)及[清单扩展](spec/reference/app-events.md)。

[管理 Remote Agent 的接入目标](goal-shaping/current/host-events/design.md#ra-management)区分 Agent 自我管理、通过普通 Service 管理 RA 和按文件编辑 RA 定义。[28 个可选 Action 与本地联验范围](spec/reference/remote-agent.md) · [调用主体透传](spec/reference/ois-access.md#caller) · [跨入口与多副本验收](spec/goals/host-events.md#ra-management)

[Code Mode 目标设计](spec/reference/code-mode.md)说明怎样临时组合工具、管理代码版本，以及如何将程序发布为其他调用者可复用的 Action。[验收场景](spec/goals/host-events.md#code-mode-tests)

按阅读目的选择入口：

| 目录 | 用途 | 从这里开始 |
| --- | --- | --- |
| `guides/` | 构建、部署、调用及访问配置的操作步骤 | [Host A 截图与文件服务](guides/service-files.md)、[构建与运行](guides/build-and-run.md)、[HTTP/HTTPS/Token 配置](guides/access-configuration.md) |
| `spec/` | 后续开发遵循的当前概念、原则、架构、目标和技术契约 | [规范入口](spec/README.md) |
| `reports/` | 按版本保留已执行验证的结果和证据 | [Host A 桌面视觉验收](reports/service-files/acceptance.md)、[beta 首版验收](reports/beta/acceptance-report.md)、[访问模式验证](reports/beta/access-verification.md)、[独立 App 验收](reports/beta/app-independence.md)、[首版证据摘要](reports/beta/acceptance-evidence.json) |
| `goal-shaping/` | 已确认的目标、验收清单与讨论快照 | [beta 共识](goal-shaping/current/beta/design.md)、[oiapp 扩展共识](goal-shaping/current/oiapp-expansion/design.md)、[beta 归档](goal-shaping/archive/beta/2026-11-10-first-flow/notes.md)、[oiapp 扩展归档](goal-shaping/archive/oiapp-expansion/2026-11-20-initial-scope/notes.md) |

首次使用先读指南；修改实现先查对应规范。指南中的操作示例引用规范的完整规则，避免维护多套字段或生命周期说明。报告保留测试当时的配置、状态和结果，不代表实时部署状态；讨论归档保留历史候选与取舍，不扩大当前交付范围。

Filesystem 7 项、Browser 18 项的目标已于 2026-11-20 封板。开发从[扩展目标](spec/goals/oiapp-expansion.md)与[Action、Schema 和 YAML](spec/reference/oiapps/README.md)进入。Windows 和 Linux 实测见[开发验证](reports/oiapp-expansion/verification.md)。准备发行时使用[验收清单](goal-shaping/current/oiapp-expansion/acceptance.md)。图像预算的实测依据保存在[小字对照实验](goal-shaping/archive/oiapp-expansion/2026-11-20-initial-scope/image-preview-review.md)。

Service 与官方 File Store 首版已交付。通过 Host A 的交互桌面、服务端 AList v3.66.0 和 MCP 图像完成了 Agent 读图验收。[首版目标](spec/goals/service.md) · [Service 发布接口](spec/reference/service.md) · [设计讨论归档](goal-shaping/archive/service/2026-11-23-first-release/notes.md)

新增文档放入对应目录，并同步本入口和受影响的链接。根目录仅保留导航，运行数据、凭据及原始测试日志仍留在 Git 忽略的 `.local/`，不随报告提交。

[`loom-oi` 管理配置](../apps/loom-oi/README.md)与 [`skills` 读取权限](../apps/skills/README.md)沿用两款独立 App，按普通 Service 授权组合。[当前目标](goal-shaping/current/service-management/design.md) · [接口与验收](spec/goals/service-management.md) · [封板归档](goal-shaping/archive/creator-workspace/2026-11-24-service-skills/notes.md)

## 早期架构设计

2026-10-31 的[分布式能力架构设计稿](distributed-architecture-conclusions.md)记录了 Node、Workload、Capability 和 Magpie 接入的早期方案，附有四张架构图。已交付版本的领域模型和接口见[当前规范](spec/README.md)。
