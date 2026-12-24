# App 实例自动发布与授权

<a id="instance-acceptance"></a>

## 独立部署验收（目标，待实现）

一次安装并启动后，获准使用该实例的人可以直接发现和操作它。OIS 自动核验并发布真实成员。移除 Service、vMCP 和单独的发布编排，独立使用 OI 无需 RA、Env 或人为拼装工具。见[实例契约与切换](../reference/service.md#instance-publication)。

| 场景 | 通过条件 |
| --- | --- |
| 空设备接入 | 先只装包，不产生可调用实例。启动 Browser，分别模拟发布受限、已发布但无消费权、已有明确预授权。管理员能定位缺项，补齐后原实例直接可用，不要求再建发布对象。 |
| 同一入口，不同主体 | 不运行 RA。两人通过同一个 MCP 入口分别获准看页面和操作页面。逐项核对 HTTP 与原生调用的权限等价，不能以猜到成员名或缓存旧目录取得额外权限。 |
| 升级和收权 | 单独授予一个 Action 后升级新增能力，原主体仍只有该项。整实例策略也不能超出已批准边界。撤销使用权后阻断旧引用、委托和下一次派发。 |
| 断线、重连、重建 | Windows 从 OIS-B 重连到 OIS-C。离线期间不能执行，同一来源重报不重复，核验后仍可调用。删除重建同名实例后旧选择不能接管。 |
| 事件与组合 | 微信实例上报一次事件，按订阅投给 Today Use 原有 Action。分别撤销订阅权、目标执行权，不能继续交付或借 Code Mode 子调用绕过。 |
| 选择与项目范围 | [双 Host 联验](ra-workspaces.md#environment-targets)中跨视图核对同一份选择。普通实例与项目各自有稳定身份。管理权限和项目专用成员不作为额外工具泄露。 |
| 清退旧入口 | 对照旧绑定逐项迁移，不能证明等价时标为待重配。旧 Service 管理、调用、MCP 地址和 vMCP 字段均不能继续授权或派发。 |

保留授权前后目录、目标实例的实际操作结果和带来源的回执。下列首版记录只证明旧链路。

## 历史验收 · Service 与 File Store 首版目标

**状态**　首版已实现并通过 Host A 桌面端到端验收。Agent 从 Filesystem 返回的 MCP 图像中读出了当次屏幕上的盲码，与独立记录相符。设计于 2026-11-23 在 beta `e40e35b7` 基线上封板。[本次验收记录](../../reports/service-files/acceptance.md) · [复现指南](../../guides/service-files.md)

## 交付范围

1. 发布者可从多个 Host 和 App 选取已有 Action，配置一份 Service 并发布 MCP 入口。来源在发布时确定。同一来源可进入多份 Service，各入口按自己的成员和访问规则提供调用。[发布模型、接口与迁移](../reference/service.md)
2. 随项目交付普通 OIApp `file-store`。它在部署方选择的 Host 上使用本地 OIC，接通服务端 AList 的 WebDAV 挂载，提供上传、存储目录浏览、完整路径查找和按引用取回。[File Store 契约](../reference/oiapps/file-store.md)
3. Windows Host A 上的 `computer-use.screenshot` 采集交互桌面，返回本机 PNG 相对路径和像素尺寸。由 Agent 选择、排序并调用截图、文件和看图 Action。Service 负责组合和发布，文件原件通过 App 与存储之间的连接传输。

## Host A 的验收

用户请 Agent 看一眼 Host A 的屏幕。发布者已将 A 的截图、所需 File Store 能力和 `filesystem.view_image` 发布到测试 Service。截图输出位于截图 App 可写、File Store 可读的位置。取回目录也在 Filesystem 的允许范围内。

| 步骤 | 可观察的结果 |
| --- | --- |
| 发现与截图 | Agent 通过 Service 的 MCP 入口发现工具，调用固定到 A 的截图成员。Host A 为此次请求生成实际桌面原件。 |
| 上传与定位 | A 的 File Store 上传原件并返回存储路径及 `file_ref`。持有完整路径可以找回同一引用，只知道目录时可以从可见条目找到对应文件。用此次回执或请求标识核对并发截图的归属。 |
| 取回与看图 | 用此次 `file_ref` 从后端读回到区别于源文件的位置，核对字节数和摘要，再通过 `filesystem.view_image` 将读回的图像交给 Agent。 |
| 用户结果 | **Agent 说出屏幕上可辨认的窗口、文字或画面内容，回答与 Host A 当时的桌面相符。** |

这条链路同时验证了跨 App 发布与文件保存。业务回执用于核对原件，最终验收依据是目标 Agent 对图像内容的回答。

## 跨 Host 使用与后续范围

文件引用应能由其他获准访问同一实际存储范围的实例独立解析。A 上传后，B 可以在文件保留期间稍后取回，完整原件依次经过 A、后端和 B。不同存储之间由接收端签发限时写入目标，属于后续扩展。

本版验收使用服务端 AList v3.66.0 的 Local 挂载。除 Host A 桌面视觉验收外，独立 Linux Host B 也已仅凭目录列举、按路径查回引用，再下载并校验与 A 一致的原件。其他存储驱动需另行验证。旧管理接口和旧 REST 字段在本版继续兼容。[Service 迁移规则](../reference/service.md)
