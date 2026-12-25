# loom-oi

基础 App 与 Workspace Bundle 的 Loom DevOps 发布输入由
`scripts/build-devops-input.py` 和 `deploy/release.py` 构建。不可变制品、
来源绑定探针和站点审批边界见 `docs/devops.md`。

OI 让不同机器上的应用发布能力，供获准的 Agent、程序和其他应用发现与调用。OIS 管 Service、固定来源、授权和路由。独立 OIC 管设备、包、实例和 worker。已有程序可嵌入 OIC SDK。业务逻辑留在应用内，OI 可以独立运行。

## 选择接入方式

| 需要做什么 | 从哪里开始 |
| --- | --- |
| 查看已授权目录，调用或订阅 | [HTTP API、MCP 与 SSE](docs/spec/reference/ois-api.md)。HTTP 和 MCP 调用 Action，SSE 下行交付获准事件。 |
| 让设备或已有服务提供能力 | [独立 OIC](docs/spec/reference/cli.md) 与 [Go SDK](sdk/oic/README.md) 使用 WS/WSS。[Rust SDK](sdk/rust/README.md) 可复用宿主的 Core，通过 Redis Streams 接入 OIS。 |
| 从设备上的事件调用已有 Action | [应用清单与订阅](docs/spec/reference/app-events.md) · [微信和 Today Use 联验](docs/spec/goals/host-events.md#wechat-today-use)。 |
| 部署工作区、安装应用、发布程序 | [Workspace](apps/workspace/README.md) · [内置管理 App、Bundle 和可选 Registry](docs/spec/reference/packages.md) · [Code Mode](apps/code-mode/README.md)。 |
| 同时使用 Remote Agent | [双向接入](docs/spec/architecture/host-events.md) · [工作区与普通 Service](docs/spec/reference/ra-workspaces.md) · [多台设备上的同名操作](docs/spec/goals/ra-workspaces.md#environment-targets) · [RA 管理与自身维护](docs/spec/reference/remote-agent.md)。 |

## 从源码开始

安装 Go 1.26+ 和 Python 3，把 [loom-core](https://github.com/wyw-ai/loom-core) 与本仓库放在同一父目录。按目标平台构建发行目录。Windows 上使用 Shell App 还需要 PowerShell 7。

```powershell
python scripts/build-workspace.py --os windows --out build/standalone
./build/standalone/install.ps1 -Workspace C:/work/loom
```

在 Linux 上使用 `--os linux`，进入构建出的目录后，选择 `./install.sh --workspace /absolute/path` 或 `docker compose up -d --build`。检查 [Compose 定义](scripts/standalone/compose.yaml)中的端口和挂载，容器中的 OIC 只能使用实际挂载的环境。独立安装脚本会创建本地 OIS 与 OIC，按需初始化工作区。指定项目根前先确认目录范围，状态和凭据放在项目之外。

只需把另一台机器接到已有 OIS 时，在这台机器上用 `oic connect <url>`，由管理员确认配对范围。设备上线、管理设备、发布应用与消费 Service 分别授权。可以先不配 Registry。要管理项目时在该 Host 安装[工作区组合](scripts/workspace/bundle.yaml)，核对管理入口和各工作区的执行入口。

## 开发与验证

- [规范入口](docs/spec/README.md)列出当前接口、设计边界、实现依据和待验证场景。[架构与部署](docs/spec/architecture/system.md)说明各进程的职责和数据流。
- [文档导航](docs/README.md)区分构建指南、已确认的目标和历史验收。首版双机脚本绑定特定示例环境，不用于新装。
- [独立 App 目录](apps/README.md)和[应用清单与协议](docs/spec/reference/app-runtime.md)说明如何接入新应用。
