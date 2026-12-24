# 系统结构与交互

OI 通过 Service 发布有固定来源的 Action 和 Event。单机可独立运行，多副本按逻辑部署共享持久状态。下面用一次 Shell 调用展示执行边界，双向通信、事件与多副本见[完整链路](host-events.md)。[概念模型](../concepts/model.md) · [验收范围](../README.md)

<a id="device-join"></a>
## 消费方与设备独立接入

OIS 管理 Host 身份、通道、发布、消费授权及路由。OIC 在本机核对邀请，安装经确认的 Bundle，托管服务并持久保存连接。Workspace 管理 App 创建聚合服务。消费方可自带安装入口、产品界面和自身的身份映射，OIS 不负责消费产品的 Agent 或会话配置。邀请只关联受托签发者、本次 Host 和特定服务的消费上限。关闭此扩展不影响独立的 [CLI 配对与安装](../reference/cli.md#target)。

OIS 从已核验的登记中为[消费目录](../reference/ois-api.md#consumer-source)的每个可见 Action 提供来源。同一 Service 的不同成员可以落在不同 Host。消费方可用名称和系统信息帮助人或模型区分设备。以 [RA](../reference/ra-workspaces.md#ra-selection) 为例，它在自己的授权快照中把模型操作名和目标解析为一个具体成员。OIS 仍按原 Service、成员、来源与授权派发，Host 改名不会把在途调用移给另一台设备。

## 调用链与进程边界

以下是 HTTP 和 MCP 调用单个终端成员的路径。

```mermaid
flowchart LR
    A[Agent / 消费者] --> M
    A --> H
    subgraph OIS[OIS 进程]
        M[MCP 接入] --> V
        H[HTTP API 接入] --> V
        V[Service 访问范围] --> T[发布成员]
        T --> B[固定绑定: channel / app / action]
    end
    B --> C[OIC 进程]
    C --> W[App worker 进程]
    W --> S[Bash / PowerShell 及其子进程]
```

Service 及其固定来源的成员由 OIS 管理。OIC 主动向 OIS 建立 WS/WSS 长连接，并通过 JSON Lines 与 App 的 worker 通信。业务结果沿原链返回。[Service 发布与调用](../reference/service.md)

接入 Core 后，OIS 把调用处理与持有实际连接的进程分开。原客户端保留 HTTP 和 MCP，外部订阅者可接入 SSE。OIS 定义[统一接入协议](../reference/ois-access.md)。RA 内嵌 OIC SDK，复用自身 Core 直连所选 OIS 的 Redis。独立 OIC 使用同一 SDK 经 WS/WSS 传递应用上报、订阅、主动调用及回执。已有 worker 仍可只处理 Action。RA 在进程内提供可选的 [remote-agent 管理 App](../reference/remote-agent.md)。Agent 自我管理由 RA 直接处理。[目标架构图与交互](host-events.md) · [事件触发已有 Action](host-events.md#action-binding) · [应用协作验收](../goals/host-events.md)

| 模块 | 承担的状态与责任 | 实现位置 |
| --- | --- | --- |
| OIS | 持久通道、Service 与兼容配置，在线连接和登记快照、单次调用关联、消费访问检查 | `cmd/ois`、`internal/ois` |
| OIC | 本机配置、App 加载记录、有效 runtime、worker、参数适配和中心登记 | `cmd/oic`、`internal/oic` |
| 主工程协议 | OIS/OIC 的业务无关消息封装、错误、可信 context | `internal/protocol` |
| Shell App | Linux Bash 和 Windows PowerShell 7、平台终端、输入输出、执行句柄与子进程 | `apps/shell` 独立模块 |
| 设备接入与嵌入式接入 | WS/WSS 会话和 Core 传输分别由 [Go SDK](../../../sdk/oic/README.md) 与 [Rust SDK](../../../sdk/rust/README.md) 提供，宿主决定实际能力 | `sdk/oic`、`sdk/rust` |
| OIC 进程托管 | worker 进程组、后代监督与生命周期清理兜底 | `internal/procgroup` |
| CLI 运行管理 | 后台启动、本地回环控制、PID、状态与停止 | `internal/servicecmd` |

同一份 Shell 工程按目标平台构建。Linux 和 Windows 的 OIC 均登记 `shell.exec_command` 与 `shell.write_stdin`，Service 通过通道区分两台 Host。两个 Action 在各自 Host 共用同一 worker，以便用原执行句柄接续输入和输出。解释器和终端实现在平台包内，执行配置来自本机 `app_config.shell`。

`apps/` 是本仓库收录独立 App 的位置，不是 OIC 插件编译目录；第三方 App 可从任意目录加载，无须修改 OIC。当前各 App 自有少量协议类型与进程管理实现。worker 侧的本机协议与宿主使用的 OIC SDK 分层独立。开发与交付入口见 [apps](../../../apps/README.md)。

<a id="deployment"></a>

## OI 独立部署与初始化

[构建脚本](../../../scripts/build-workspace.py) 生成带 OIS、独立 OIC、可选应用和 [Compose 定义](../../../scripts/standalone/compose.yaml)的发行目录。手动部署由 `install.sh` 或 `install.ps1` 串起本机 CLI。Linux 发行目录中运行 `docker compose up -d --build`，由 `prepare` 先准备持久配置，Redis、OIS 和 OIC 按依赖启动。该 Compose 只示范单套服务，不会搭建多副本 PostgreSQL 集群。脚本属于发行层，应用 Bundle 仍是纯声明。Core 内嵌于需要它的进程。

| 安装对象 | 第一次启动 | 再次执行 |
| --- | --- | --- |
| OIS | 按部署方式准备或连接持久库和事件后端，完成迁移，准备身份和管理凭据。就绪后接受设备配对 | 沿用部署身份和授权。多副本协调迁移和首次引导，已配对设备可重连 |
| 独立 OIC | 初始化配置、Host 身份和包目录，提供进程内 `oic`。用户指定 OIS 并确认管理对象与范围。自动化部署可预置等价的受限配对授权 | 沿用 Host、Channel、实例期望状态和授权。断线后补报登记，不恢复已撤销的发布 |
| 可选应用 | 从交付目录、可信地址或已配源安装。可在服务端 Host 上用普通 OIC 托管 Registry 与 File Store，也可使用其他发行源 | 复用安装记录和用户改动。停用或移除的应用不会被常规重启重建 |
| 上层组合 | RA 发行程序可引用 OI 组件并追加自己的安装清单，也可直接配对已有 OIS | 区分本次创建和外部复用的资源。重装或移除组合时不接管已有 OI、删除其数据或重新发放权限 |

独立 OIC 可在另一台设备上后加入，不需要数据库或 Redis 地址。容器只能管理所获挂载和运行环境。部署验收先用普通客户端完成独立链路，再进行[跨仓联验](../goals/packages.md#windows)。

<a id="distribution"></a>

## 从设备管理到应用可用

`oic` 是独立 OIC 在进程内实现的 App。[设备管理集成用例](../../../internal/integration/device_management_test.go)覆盖配对和安装。下图描述获准安装、发布与消费的协作顺序，各阶段按真实回执确认。接入后，OIS 通过同一套 Service 调用和 WS/WSS 连接将管理 Action 送到这台 Host。用户只批准连接时不授予远程管理权。只嵌入 SDK 的应用不随之获得设备管理功能。

```mermaid
sequenceDiagram
    participant A as 获权客户端
    participant S as OIS
    participant C as 目标 OIC
    participant H as 内置 oic 与宿主管理模块
    participant W as 应用实例
    C->>S: 配对并登记内置管理成员
    S->>S: 按确认范围发布管理 Service
    A->>S: 核对设备、查重、预览安装
    S->>C: 按固定来源派发
    C->>H: 解析来源、输入和实例变更
    H-->>C: 计划及权限差额
    C-->>S: 安装计划
    S-->>A: 返回计划及发布、消费条件
    A->>S: 按已批准的计划提交
    S->>C: 核验调用和管理范围
    C->>H: 校验产物并安装
    H-->>C: 安装记录和已批准的实例操作
    C->>C: 核对原实例，按计划创建或复用
    C->>W: 托管实例
    W-->>C: 就绪与实际成员
    C->>S: 登记并按声明代申请托管发布
    S->>S: 校验来源、发布权和获批消费范围
    S-->>A: 发布结果及获准目录变更
    A->>S: 按使用身份重查并调用新成员
    S->>C: 校验当前权限、来源与修订
    C->>W: 执行 Action
    W-->>C: 实际结果
    C-->>S: 关联原调用
    S-->>A: 调用回执
```

本机 CLI 在同一宿主模块提交操作。远程客户端无需得到主机凭据。可选 Registry 负责分发版本，OIS 负责列出可用成员。目标机取件时使用源方授予的读取路径，不能只靠另一个身份的 `file_ref`。具体见[包、安装计划与内置管理接口](../reference/packages.md)和[CLI](../reference/cli.md#target)。

图中展示请求装好即用的普通单包。一次 `install_app(plan_id)` 提交计划，Host 内部逐步检查和执行。仅请求安装时保留包记录即返回。Bundle 可按清单初始化实例，调用方先核对结果再决定是否还需启动。管理应用可动态申请托管发布。旧应用没有声明时，获授权的调用方仍可通过普通 Service 管理接口发布。[发布规则](../reference/service.md#managed-publication)限定谁可维护、更新和撤回。服务更新只通知客户端重新核对，客户端自行决定哪些会话使用新成员。

### 工作区管理与执行

新工作区使用 [Bundle 与管理实例](../../../apps/workspace/README.md)。已有内置管理和按 Host 聚合的流程只作[存量核查](../reference/ra-workspaces.md#legacy)。下图从 OIC 按安装计划启动管理实例开始。Workspace OIApp 保存项目期望状态，RA 插件理解管理与执行用途。现行管理和执行使用 HTTP，接入 Core 后由原生命令和回执完成同一操作。

```mermaid
sequenceDiagram
    participant R as RA
    participant S as OIS
    participant C as Host 上的 OIC
    participant M as workspace 管理 App
    participant A as 工作区 App 实例
    C->>M: 启动管理实例并交付初始化参数
    M->>C: 申请发布管理 Service
    C->>S: 提交登记及获准的托管申请
    alt 已指定首次初始化参数
        M->>M: 按稳定身份保存默认项目
    else 后续管理
        R->>S: 从已授权目录发现并调用管理成员
        S->>C: 核权后转交固定来源
        C->>M: 调用创建或修改 Action
    end
    M->>C: 按定义请求所选包的实例
    C->>A: 在获准环境内配置、启动、核对
    A-->>C: 实际能力与状态
    C-->>M: 返回实际实例与成员
    M->>C: 选择项目成员，声明执行 Service 和 metadata
    C->>S: 提交真实登记、管理主体和发布申请
    S->>S: 核验来源与范围，按修订更新 Service
    S-->>R: 通知授权目录变更
    R->>S: 按当前消费身份刷新目录
    S-->>R: 返回获授权的发布、绑定和元数据
    R->>R: 插件识别项目，按 Agent 范围供新 Session 选择
    R->>S: 调用已选项目的成员
    S->>C: 复核授权、来源和绑定后派发
    opt 目标扩展：项目按主体分配且动作需要目录
        C->>M: 在已授权实例范围内请求解析经核验的主体
        M-->>C: 返回限定本次调用的目录引用与修订，或拒绝
    end
    C->>A: 仅在范围核验通过后交付原实例执行
    A-->>C: 结果
    C-->>S: 回执
    S-->>R: 可关联的调用结果
```

管理入口独立于项目的启停状态。工作区实例只接受对应执行范围内的调用。停止、重试、部分可用及撤权规则见[管理与执行契约](../reference/ra-workspaces.md)，跨仓验证见[Mac 双项目验收](../goals/ra-workspaces.md#mac-ws-01)。

**下一版的目录解析。** 调用方证明策略所需的主体，OIS 核实真实调用、委托和授权，OIC 通过通用受限调用把依据交给官方 Workspace。管理 App 解析绑定，执行成员校验并落实本次有效根。上述解析属于 Host 内部协作，不让模型自行调用管理 Service。调用链缺少可信依据、目标范围失配或已归档时停止派发，不能换用其他根。详见[按身份分配与归档](../reference/workspace-directories.md)。

## 已封板的 Filesystem 与 Browser 扩展

HTTP 与 MCP 均通过 Service 中的固定成员调用 OIC 上的本地 worker。Filesystem 的 Go worker 持有根句柄和写入锁。Browser 的 Node.js worker 启动随包 Chromium，维护页面、会话、事件和 profile。两者可独立安装，普通业务结果沿用现有 JSON 通道。[扩展目标](../goals/oiapp-expansion.md) · [两个 App 的技术参考](../reference/oiapps/README.md)

对于两项图像 Action，扩展版 worker 在受控端编码预览，OIC 在 worker 握手和 OIS 连接两处核对结果能力，OIS 负责将同一有界结果映射到 HTTP 或 MCP。图像字节在调用响应中通过 OIS，文件和浏览器持久状态由受控机管理。Windows 的正常调用及混合版本测试见[开发验证](../../reports/oiapp-expansion/verification.md)。[宿主协议](../reference/app-runtime.md) · [消费端映射](../reference/ois-api.md)

## 启动、加载和发现

1. `ois start` 首次运行从 YAML 导入通道、Service 或旧格式的 Tool/vMCP 定义，以后从持久配置加载发布关系。
2. `oic start` 读取 Host/通道/连接配置，恢复已保存的 App 加载记录，并主动连接 OIS。OIS 核对通道与 Host 绑定；该通道启用 Token 时同时校验凭据。
3. `oic load app.yaml` 解析 Action、Schema 和有效 runtime，启动所需 worker，发送 `start` 并等待 `ready`。所有本地入口成功后才发布完整 App；部分初始化失败回收本次资源。
4. OIC 上报 Host、App、Action 和就绪状态。OIS 更新来源目录，已登记的描述和输入 Schema 可用于发布成员。本地 ready 与中心 registered 分别显示。
5. 管理者在 Service 中用发布名引用固定的 `channel/app/action`。消费者可在 `/mcp/{service_id}` 发现工具并调用，也可通过 HTTP API 指定 Service 和成员的发布名调用。

准确的 CLI 与字段分别见 [CLI](../reference/cli.md)、[配置](../reference/configuration.md)和 [App runtime](../reference/app-runtime.md)。

## 一次命令与持续执行

现行 OIS 校验 Service 的访问规则与成员关系，取得当次固定来源并生成 `call_id`，通过在线通道发送 `invoke`。OIC 按本地定义适配输入并转给 worker，可信身份随 context 传递。

worker 执行 `exec_command`，在本次等待窗口结束时返回输出。命令已结束时返回退出码；仍在执行时返回 `session_id`。消费者继续调用同组 `write_stdin`，每轮是新的调用，但操作同一个命令执行。空 `chars` 用于读取后续输出，非空输入需要原执行具有交互终端。

终端输出由 App 持续采集并分批交付，不使用专用 stdout 订阅或 MCP Tasks。结果载荷对 OIS/OIC 保持业务透明；终端结果字段和取消语义见[终端参考](../reference/terminal-actions.md)。

## 断连、卸载和重启

| 事件 | 责任与边界 |
| --- | --- |
| 通道断开 | OIS 停止向其投递新调用；交付后未获结果的调用可能返回 `CALL_RESULT_UNKNOWN`。不缓存离线命令等待执行。 |
| OIC 重连 | 使用原通道配置重连并重新登记；旧连接的迟到消息不能覆盖新状态。若原 worker 仍活着，已知执行句柄可按原身份范围接续。 |
| 重复 load | 相同有效定义不重复启动；定义变化须先卸载。无文件监听热更新。 |
| unload | 拒绝新调用、撤登记、回收 App 执行并移除加载记录。 |
| OIC stop / worker 退出 | 回收其托管资源；stop 保留加载记录，worker 崩溃不自动重启。 |
| OIC 再次 start | 重新加载已保存记录；新的 worker 不恢复旧执行句柄。 |
| OIS 重启 | 加载持久配置，在线视图由重新连接与登记恢复；不承诺旧在途调用恢复。 |

Linux 使用 PTY 和私有 subreaper 监督普通后代，Windows 使用 ConPTY 和 Job Object。它们负责当前托管范围内的资源回收；不是对恶意程序的隔离沙箱。

## 管理、消费与本地控制

OIS 管理 API 修改发布定义并查询登记。MCP/REST 按 Service 和固定成员核权。OIC CLI 的 `load/unload` 管本机开发加载。远程安装须通过另行授权的[内置 `oic` 管理 Action](../reference/packages.md#oic-management)，由目标 Host 核准来源和计划。

OIS/OIC CLI 使用独立的本地回环管理接口，其自动生成的控制凭据与公开 OIS 的可选 Token 分开。手写配置即使未启用公开 Token，内部回环控制仍要求认证。

业务参数不能更改固定来源或 runtime；同 Tool 不原位换绑，配置变更仅影响后续请求。配置、登记、命令状态的持久化边界各自独立，不能把“配置可恢复”理解成“执行可恢复”。
