# 目录与工程约定

本页描述代码、配置、文档和运行产物组织。接口与字段见同目录的 [CLI](cli.md)、[OIS API](ois-api.md)、[配置](configuration.md)、[App runtime](app-runtime.md)及[终端 Action](terminal-actions.md)。

## 跨仓分工目标

本仓维护协议、SDK、OIS、OIC 和官方基础应用。OIC 内置设备管理 `oic`。Workspace、Filesystem、Shell、Skills、Code Mode、File Store、目录应用和可选 Registry 各自按包提供。工作区 Bundle 组合独立的应用，运行时由实际实例维护状态。

- [工作表和文稿](work-data.md)计划在本仓按 `apps/sql-use/` 和 `apps/obsidian/` 两个独立官方包交付，分别管理工作库和 Vault 文稿。它们按需安装和授权，不随工作区默认开启。工程和交付件沿用 `apps/filesystem/` 与 `apps/file-store/`。[memory-use](https://github.com/wyw-ai/memory-use) 独立维护记忆的存储、索引和跨来源关联。One 负责按授权归集实际使用依据。
- [官方 Workspace](../../../apps/workspace/README.md) 统一维护共享目录、可信主体绑定、归档记录和可选 WebDAV 映射契约。目录策略与状态在 `apps/workspace/`，通用受信上下文由 SDK、OIS、OIC 传递核验，各项目成员约束实际操作。RA 提供获准的身份依据和工作区选择。组合仓负责站点配置、外部 WebDAV 服务和迁移联验。详见[目录规范](workspace-directories.md)。
- [loom-oi-apps](https://github.com/wyw-ai/loom-oi-apps) 承接通用功能应用。Browser、Computer Use 计划连同平台构建、CI、使用文档和回归用例迁入。迁移前仍沿用下表的实际路径。完成应用身份、动作、包校验和授权联验后，再切换发布来源和示例引用，移除重复实现。
- 本仓定义[规则引擎与 Code Mode 的协作](rule-engine.md#evidence)。[Chat 适配器](https://github.com/wyw-ai/loom-chat/blob/main/docs/spec/reference/actions.md)由聊天仓维护，[模型推理与媒体取证](https://github.com/wyw-ai/loom-oi-apps/blob/main/docs/spec/architecture/inference-and-media.md)由通用应用仓维护。按需发布和授权，OIS 不内置模型和聊天业务逻辑。
- [loom-devops-use](https://github.com/wyw-ai/loom-devops-use) 管部署意图、版本、依赖与恢复。普通设备可以只装 OIC，通过获准的设备管理成员接受应用维护。按[安装与升级规则](packages.md)核实发布源、摘要、安装主体和共享引用。执行器不绕过 OIC 修改应用安装目录、worker 或托管关系。
- 使用已有主机、绑定沙盒或把 OIC 放入容器，都不改变 OIS 对 Service 的[来源与授权校验](service.md)。部署容器、安装 App、发布 Service 与实际调用分别核验。主机可在没有远程管理入口时从本机安装或恢复。

## 源码与交付

| 路径 | 职责 |
| --- | --- |
| `cmd/ois/` | OIS CLI 程序入口 |
| `cmd/oic/` | OIC CLI 程序入口 |
| `internal/ois/` | 配置、HTTP/MCP/SSE、Core 端点、连接与调用交付 |
| `internal/oic/` | 本地配置、设备管理、包、实例、worker 生命周期与 OIS 连接 |
| `sdk/` | 应用和服务嵌入的 OIC 接入实现，见[接入协议](ois-access.md) |
| [Workspace](../../../apps/workspace/README.md) | 工作区管理、成员及[官方 Bundle](../../../scripts/workspace/bundle.yaml) |
| [Code Mode](../../../apps/code-mode/README.md) | 独立的受限代码执行应用 |
| [Registry](../../../apps/registry/app.yaml) | 可选的包与 Bundle 目录、版本与产物引用 |
| `internal/protocol/` | WS 和 JSONL 共用的业务无关消息结构 |
| [apps/shell](../../../apps/shell/README.md) | 独立 Go 模块，含清单模板、worker、会话与终端实现、构建和测试。Linux 包使用 Bash 和 PTY，Windows 包使用 PowerShell 7 和 ConPTY |
| [apps/filesystem](../../../apps/filesystem/README.md) | 扩展版独立 Go 模块，根内文件操作、图像预览、平台包生成和测试 |
| [apps/browser](../../../apps/browser/README.md) | 扩展版独立 Node.js / TypeScript 包，Playwright、Chromium、图像处理和原生平台打包 |
| `internal/procgroup/` | OIC 的 Linux/Windows worker 进程托管及回收兜底；App 自有子进程管理实现 |
| `internal/servicecmd/` | CLI 后台进程及本地控制服务 |
| `examples/ois.yaml` | OIS 初始化配置示例 |
| `examples/oic.linux.yaml`、`examples/oic.windows.yaml` | 各平台 OIC 配置示例 |
| `scripts/` | 构建、部署、MCP 客户端、验收及辅助程序 |
| `.github/workflows/test.yml` | Linux/Windows 测试、vet、Linux race 与 Windows 构建配置 |

主模块为 `github.com/wyw-ai/loom-oi`。Shell 模块 `github.com/wyw-ai/loom-oi/apps/shell` 拥有独立的 `go.mod` 和 `go.sum`，整个目录可复制到仓库外构建。主模块和 Shell 各自通过 JSONL 协议接入，CI 使用 Go 1.26.3。

包含工作区 Bundle 的跨平台发行使用 [build-workspace.py](../../../scripts/build-workspace.py)，详见[构建步骤](../../../README.md#从源码开始)。

首版验收脚本 `scripts/build.ps1` 在 `dist/{linux,windows}-amd64/` 生成 OIS/OIC，在 `dist/apps/shell-linux/` 和 `dist/apps/shell-windows/` 生成对应平台的 amd64 Shell 包。单独构建 Shell 时输出到 App 内的 `dist/`。[构建步骤](../../../apps/shell/README.md)

App 需要一份 YAML 描述及可用的 runtime 入口。Shell 的发行清单均命名为 `app.yaml`，Linux 包启动 `runtime/oiapp-shell`，Windows 包启动 `runtime/oiapp-shell.exe`。两个 Action 共同使用同一个 worker。[App runtime](app-runtime.md)

## 文档入口

| 位置 | 阅读用途 |
| --- | --- |
| [docs/README.md](../../README.md) | 文档总入口，按使用、开发、验证与历史回溯选择阅读路径 |
| [docs/spec](../README.md) | 后续开发查阅的当前项目规范，按职责维护正文与导航 |
| `docs/guides/`：[运行指南](../../guides/build-and-run.md)、[访问配置](../../guides/access-configuration.md) | 构建、部署、连接、调用和验证的操作步骤；完整规则引用 spec |
| `docs/reports/beta/`：[首版报告](../../reports/beta/acceptance-report.md)、[访问模式验证](../../reports/beta/access-verification.md) | 按版本保留已执行验证的配置、结果与证据摘要 |
| `docs/goal-shaping/current/beta/` | beta 已确认设计共识与首版完成标准；设计本身不证明已实现 |
| `docs/goal-shaping/archive/beta/2026-11-10-first-flow/` | 已结束讨论的设计、笔记和图集快照；后续演进不继续改写该快照 |
| [Filesystem 与 Browser 开发契约](oiapps/README.md) | 封板后的规范入口，含两个 App 的输入输出 Schema、发行清单、OIC/OIS 配置与调用样例 |
| [oiapp 扩展封板归档](../../goal-shaping/archive/oiapp-expansion/2026-11-20-initial-scope/design.md) | 截至 2026-11-20 的设计快照、取舍和实验，发行验收依据见[扩展目标](../goals/oiapp-expansion.md) |

后续开发先从[规范入口](../README.md)按改动范围查阅。修改能力时同步相关契约、使用步骤和导航；验收证据保留当时条件，不能把历史 HTTPS 地址或未提交状态当作当前部署、Git 状态。

## 本地产物与验证

`dist/` 保存构建产物，`.local/` 保存本次部署配置、凭据、证书、原始日志和验收记录，`.runtime/` 是忽略提交的运行目录之一。这些目录及可执行文件、测试产物不进入 Git；可提交的证据摘要使用脱敏内容和校验值。

OIS/OIC 的数据路径由配置决定；部署包、App、持久配置与运行状态的具体路径不是源码目录的固定要求。`state_dir` 的本地控制文件、OIS 的持久定义、OIC 的加载记录和 App 的内存执行状态互不等价，详见[配置参考](configuration.md)。

代码验证使用 `go test -count=1 -timeout=180s ./...` 与 `go vet ./...`。CI 在 Linux 和 Windows 上分别测试独立 Shell 模块，并对 Linux 根模块和 Shell 运行 race 检查。真实 PTY/ConPTY、长命令和进程回收在目标平台验证。[运行指南](../../guides/build-and-run.md)

当前工作使用 `beta` 独立 worktree；保留 main、alpha 和历史实验 worktree，尤其不修改 alpha 的未提交内容。规范维护和讨论归档不自动触发 commit、push、发布或重新部署。
