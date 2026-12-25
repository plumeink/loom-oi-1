# OIApp 分发、Bundle 与包管理

**目标变更，待实现。** 按[实例发布契约](service.md#instance-publication)，启动并登记实例后自动发布。安装计划展示实际成员、来源、作用范围与权限差额。只装包不启动、只配对不授权，管理权和使用权分开。目标移除 `service` 声明、安装参数与托管申请，Registry 发现改用受信只读实例及获准查询操作，不通过 Service ID 选源。

**现行实现。** 以下安装参数和命令按当前版本核对。[设备管理接口](../../../internal/oic/management.go) · [安装器](../../../internal/oic/install.go) · [CLI](cli.md) · [目标时序](../architecture/system.md#distribution) · [新版联验](../goals/packages.md)

<a id="device-join"></a>
## 受托设备邀请

独立部署默认不配置 `device_invites`。显式启用时，`issuer_env` 指向专用签发凭据，`consumer_env` 指向预先指定的消费凭据，`managed_app` 与 `capability` 限定可发布的管理实例与可消费的聚合服务。签发者不能自选消费凭据、管理 Action 或通配范围。

`POST /api/v1/host/invitations` 使用签发凭据，正文只接受 `subject` 这一不透明标记。返回实例、Host、配对标识、短期兑换信息和到期时间。安装方补充设备可访问的 `url`。本机确认后走标准 Host 兑换与通道，发布首个符合限定的聚合服务时绑定来源与成员。目录中的 `metadata.enrollment_subject` 由 OIS 标注，App 自报无效。管理服务和将来新增的工作区不自动分享。

在 OIS 根配置中可选加入以下策略。两个环境变量分别保存独立签发凭据与既有消费凭据。仅向受托签发方提供前者。关闭此功能时，标准配对、Bundle 安装、发布和消费仍可单独使用。

```yaml
device_invites:
  issuer_env: OI_JOIN
  consumer_env: OI_ACCESS
  managed_app: workspace-manager
  capability: loom.workspace.v1
```

发布者可从 OI 仓库根目录构建供 Windows x64 设备使用的独立客户端包。

```sh
python scripts/build-workspace.py --os windows --arch amd64 --device-archive --out oic-windows-amd64.zip
```

接入包也可引用设备自动发现的 Registry。此时 ZIP 只携带客户端和安装清单，设备不需要预先填写 Registry 地址。

```sh
python scripts/build-workspace.py --os windows --arch amd64 --device-archive --registry-publisher polaris-b --offer-code-mode --out oic-windows-amd64.zip
```

安装清单只指定发布者和是否提供 Code Mode 选项。接入时必须匹配邀请中的站点与实例身份。安装器选择该发布者适配本机的最新非弃用版本，锁定摘要再安装，记录来源供后续 `oic upgrade bundle:workspace --version latest --restart` 和 `oic upgrade code-mode --version latest --restart` 使用。Code Mode 默认不勾选，选择后仅在本机启动。工作区的读写、Shell 和 Skills 独立确认。升级增加固定设置时需在设备上先预览，按 CLI 文档明确授权。如受邀设备的服务绑定修订发生变化，管理员需复核工作区的授权范围。

接入包不包含邀请和服务器配置。同一制品可供多台设备使用，每台设备单独申请邀请、确认目录并生成自己的身份。命令见 [OIC 接入](cli.md)。

<a id="device-operator"></a>
### 受邀设备的管理接口

只有启用了设备邀请的站点提供该入口。使用签发方专用凭据和 `Loom-Expected-Instance` 请求头。消费凭据、工作区执行授权和普通 Agent 不能管理设备。每次检查邀请绑定、Host 身份和当前通道，跨副本通过 Core 路由到持有连接的 OIS，持有方再次验证权限。设备须通过安全通道且已[在本机授权](cli.md#app-management)。内置管理 App 不对受邀通道发布为普通 Service。

| 请求 | 正文与结果 |
| --- | --- |
| `POST /api/v1/host/devices` | 仅传 `subject`。列出该受托对象的设备、在线状态、平台、架构、管理状态和获准操作。离线时仍能识别设备。 |
| `POST /api/v1/host/devices/{channel}/actions/{action}` | 传 `subject` 和 `arguments`。目标固定为该通道的内置 `oic`。返回站点身份、调用 ID 和操作结果。 |

管理范围只包含 `get_host`、`list_apps`、`list_instances`、`list_registries`、`search_packages`、`plan_install`、`install_app`、`upgrade_app`、`uninstall_app`、`start_instance`、`stop_instance`、`remove_instance`。不能写入新来源、任意 Service 声明或管理策略。目录使用当前连接自动发现的 Registry，按设备平台与架构搜索，`publisher_allowed` 由设备核对。安装来源写作 `app/发布者/包名` 或 `bundle/发布者/包名`。提交时复查计划、来源和权限。

只允许管理该连接安装的包，或本机按名称委托的同源同发布者包。升级绑定原来源和核对过的摘要。成员变化或扩大委托须转回本机评审。启动和停止不移除实例。管理实例停止后，`list_instances` 返回受管的直接子实例 `owned_instances` 及其 `cleanup_revision`。确认移除时须提交当前修订，执行前再次检查归属、运行状态和嵌套依赖。移除只删除已确认范围内的实例记录，保留文件。其他引用仍会阻止卸载。卸载 Bundle 后以 `retained_packages` 列出保留的包。

### 设备应用的发布和资源生命周期

- 安装单个应用时，`plan_install` 可以同时传 `instance` 和 `publish: true`。OIC 从获准发布者的应用静态契约生成发布范围，有明确的 Service 声明时以声明的成员为限。OIS 把受托对象、设备、计划和授权范围绑定到返回的 `plan_id`。仅在同一范围确认安装后才允许消费。设备自己声明元数据不能替代该确认。管理接口和工作区保留各自的授权流程。
- OIS 在受邀站点的认证消费目录中返回 `metadata.device_app`、`enrollment_subject`、`publisher`、`package` 和 `instance`。消费方必须按受托对象隔离授权。服务关联具体 Host 和实例，停用后不可调用，重新启动恢复原范围。升级不得自行增加授权成员。移除后撤下发布。
- 消费方调用时把目录中的 `revision` 作为 `expected_revision` 传入。OIS 与 OIC 都核对修订。只停启或重连不会更改修订。更换制品、变更配置、升级已授权的 Action 或删除后重装会生成新修订。收到 `BINDING_CHANGED` 时应重新发现服务并核对授权。
- 应用在 app.yaml 的 `metadata.state_dir` 声明布尔值 `true`，或在包内 `contract/schemas.json` 的 `$defs.config.required` 声明需要 `state_dir`。显式配置优先。不接受发布端指定任意本机路径。预览不建目录，启动时按归属、包与实例隔离。Windows 创建受保护的私有 DACL，Linux 使用 0700。升级和卸载保留用户数据。
- 预览及提交均复查来源、当前权限和摘要。复用已验证的同一制品前重新核对文件树。升级预览的临时记录不构成安装授权。替换或卸载完成后仅回收没有其他安装、有效预览、共享成员或运行实例引用的制品。回滚完成前不删除旧版本。

### 升级后重新确认受邀工作区

受邀设备升级 Workspace Bundle 后，如果目录绑定修订或成员改变，原消费授权不会自动转移。管理员须先确认设备上的项目目录、只读设置和实例，随后使用已配置的 OIS 管理员身份，经 HTTPS 或服务器回环地址完成以下操作。邀请签发者、设备和消费者均不能批准。

1. 请求 `GET /api/v1/channels/{channel}/workspace-binding`，核对部署、通道、Host、原 Service、声明、项目 ID、包、目录策略及 `old_members`、`new_members`。服务端不提供本机真实目录路径。仅当 `active` 为 `false` 且 `confirmable` 为 `true` 时可以确认。
2. 向同一路径发送 `POST`，JSON 正文仅包含本次已核对结果的 `service`、`old_revision`、`new_revision` 和 `review_id`。四项必填。设备必须在线，当前登记必须与预览一致。若返回 409，请重新核对，不能自动改用新结果提交。
3. 再次请求 `GET` 核对 `active`，并用原消费身份检查服务目录。响应丢失时也应先核对当前状态。

此操作只恢复原邀请的消费身份和同一个项目。允许保留或删除已授予的成员，唯一可新增的是原工作区管理器的同名执行辅助动作 `directory_info`。不能增加子实例、重新加入已删除的写权限、改绑成员来源或开放管理动作。更改后以新修订和成员为准，回滚安装包不会自动恢复旧权限。

## 一套宿主管理能力，两个入口

| 模块 | 职责 |
| --- | --- |
| 独立 OIC | 持有本机配置、安装记录、包内容、实例、启动意图和实际运行状态。统一执行来源解析、预览、校验、安装、初始化、升级、卸载与实例管理 |
| 本机 CLI | 依本机权限调用宿主实现，可离线从完整本地包安装或修复。无需先连接 OIS 或发布管理 Service |
| 内置 `oic` 管理 App | 将同一实现按管理 Action 登记给获准的 OIS，无须安装额外包或启动独立 worker。关停远程入口不影响本机管理 |
| OIS | 按受信通道、真实来源和授权托管 Service，按成员核验访问并投递。不解析安装清单、不下载或执行安装包 |
| 可选 Registry OIApp | 由普通 OIC 托管，经 Service 发布官方或私有源的包与 Bundle 索引，记录发布者、版本、平台和产物引用 |
| [File Store](oiapps/file-store.md) | 可供发布者保存产物，向 Registry 提供可核对的引用、长度和摘要 |

**远程入口。** [设备配对](cli.md#target)时展示该机申请开放的管理成员、调用主体及限制。已有预授权覆盖或有权者确认后，OIC 以宿主内置身份登记并自动申请该机私有管理 Service。OIS 仅发布并授权核准的范围。只批准设备上线时不开放远程管理，可事后补授。其他应用不能凭同名清单取得内置身份。嵌入 [OIC SDK](ois-access.md) 不会自动暴露所在机器的管理能力。

**首次安装。** [手动脚本和自动 Compose](../architecture/system.md#deployment)都能在没有 Registry、远程管理入口或 Agent 时调用本机管理能力。启动脚本属于发行部署工具，包和 Bundle 不执行安装脚本。重启复用已确认的安装和初始化记录。

<a id="distribution"></a>

## 包从哪里来

1. **本地路径。** 提供 `app.yaml` 与完整运行文件，或包含 `bundle.yaml` 和所引用子包的交付目录。安装记录要能定位持久可用的包内容。开发时直接从源码加载仍用 `oic load`。
2. **发布地址。** 可从受信的 HTTP(S) 地址取清单和产物，或在本地检出 Git 仓库后按路径安装。Git 分支名、重定向后的地址和同名文件都不能代替确认过的内容版本。
3. **可选 Registry。** OIC 可从已连接的 OIS 自动发现获准的只读源，也可以手工添加独立的源。按源、类型、名称和版本解析。App 和 Bundle 重名、同名源或版本不唯一时，返回带来源和类型的候选，要求明确选择。保留官方源和私有源各自的身份与访问配置，不因一个源失败转向另一个同名包。

[当前安装器](../../../internal/oic/artifact.go)要求远程请求的最终来源与目标机批准的 SHA-256 匹配，含从 Registry 解析出的地址。可由本机管理员预先执行 `oic trust <source> --sha256 <digest>`。在请求中填入摘要或拥有查包权限均不能自行批准该来源。新来源须重新核实。

通过 Registry 分发时，发布者先把平台产物交给 File Store，核对回执后，向 Registry 提交清单与产物引用。Registry 校验发布范围、版本、平台和引用，Bundle 发布时固定可复现的清单及其子包来源。同一发布者、源、类型、名称、版本和平台下，重交相同内容返回原记录，不能用不同字节覆盖已发布版本。废弃标志供选择和升级时提示，不改变已安装实例。

跨环境推荐将发行源作为独立的只读连接。目标 Host 按已核验的源 OIS 身份、Registry Service 和凭据引用通过 HTTPS 查包，无需把本机管理入口注册到源 OIS、让业务 OIS 共享 Redis 或给消费者安装权。隔离网可选本地镜像或离线交付。源不可用只影响依赖它的查询和下载，不中断已装实例。

安装时由**目标 Host** 取得匹配的产物并核实长度和摘要。复用现行 File Store 时，上传和取件须满足同一存储域、Service 与消费身份的访问约束。仅有 `file_ref` 不足以跨身份下载。面向其他身份分发时，由发布方提供受控读取入口或限定产物和期限的下载凭证。缺少合法取件路径时，预览标明阻塞，不能把发布者凭据转交给 Agent。包体不进入模型消息或 Core 事件正文。

<a id="device-registry"></a>

### 从已连接的 OIS 发现 Registry

OIS 管理员可在根配置中用 `device_registry` 指定**一个**受凭据保护的静态只读 Service。此设置向通过 WSS 完成身份验证并登记的设备开放查包。省略时不授予这项权限。已有 OIS 使用持久目录中的 Service，修改启动配置中的 `services` 不会覆盖持久目录。以下示例假定已配置 HTTPS 监听及获准的 `store` 通道。

```yaml
device_registry: registry
services:
  registry:
    access: {require_https: true, credential_env: REGISTRY_READ}
    actions:
      - source: {channel: store, app: registry, action: search_packages}
      - source: {channel: store, app: registry, action: resolve_package}
```

来源和设备通道都需凭据。Service 至少包含以上两项，可增加下表中其余四个查询成员。成员必须来自同一通道的 `registry` 实例，名称与原 Action 一致。混入写操作、别名或事件的 Service 不参与发现。另行授权发布者。服务端保留读取凭据，登记回执只携带部署、Service 与来源绑定。OIC 使用此连接查询，每次请求都核对绑定和权限。此授权不扩展通用 Service 目录、发布、订阅或设备管理权限。

设备用 `oic registries` 检查源。自动源以连接名命名，断开后消失，重连时重新核实。远程管理只能使用本连接对应的自动源。手工源重名时优先，原默认项保持不变。短名按显式默认项、唯一手工源、无手工源时的唯一自动源依次选择。多个源无法唯一选择时请指定源。显式默认项离线时查询失败，已装实例继续运行。

当 `plan_install` 或 `upgrade_app` 显式传入 `version: latest` 时，OIC 按[版本选择规则](cli.md#包分发与实例)查询此源的全部匹配页，最多 100 页。遇到重复版本、无有效候选、游标异常或超过页数上限时终止。选中后用确切类型、发布者、包名和版本重新解析，核对摘要和废弃状态。安装计划固定解析结果，提交不会重新选择版本。

OIS 还可以在根配置加入 `registry_artifacts`，为内部产物提供按通道限制的 HTTPS 下载。将只读目录中的 ZIP 命名为 `<小写 SHA-256>.zip`。`access.json` 是从完整摘要到通道名数组的映射，`["*"]` 向所有获准设备开放，`["laptop"]` 只向指定通道开放。未列出的摘要不供发现和下载。只读目录和权限文件由部署方维护。

```yaml
registry_artifacts:
  directory: /srv/oi/releases
  origin: http://127.0.0.1:8851
```

上例要求原始产物地址精确匹配 `http://127.0.0.1:8851/<摘要>.zip`。OIS 返回其公开 HTTPS 地址下的 `/api/v1/registry/artifacts/<摘要>.zip`。设备连接地址须与该 HTTPS 地址一致。只有通过自动源解析到此同源路径的请求才附带设备通道凭据。手工输入的 URL 和第三方地址不会收到设备凭据，下载拒绝重定向。未配置 `registry_artifacts` 时保留 Registry 返回的原始地址。远程管理发起的安装仍需目标机按地址和摘要批准。

<a id="bundle"></a>

## Bundle 只描述如何安装和初始化

一个 App 可独立安装，出现在多份 Bundle 中。Bundle 没有 worker、Action、Event 或运行时身份，不向 OIS 注册。安装与升级由目标 OIC 读取清单。

| 谁使用 | 从哪里取，在哪里保存 |
| --- | --- |
| 组合的作者 | 把 `bundle.yaml` 与版本一起保存在源码仓库或发行目录。可以随包离线交付，也可以把该版本发布到 Registry |
| 本机用户、部署工具或获准的 Agent | 从目标 Host 的本地交付目录、指定地址或应用源取得清单。Agent 指定的本地路径归目标 Host 解释 |
| 目标 Host | 在项目目录之外持久保存来源、清单版本和摘要、已解析的包版本、初始化实例标识及操作结果。正式安装后持有可用的包内容，不要求原始交付目录一直存在 |
| 运行中的应用 | 持久保存项目定义及后续变更。运行时不从 Bundle 回读业务状态 |

[官方 Workspace 清单](../../../scripts/workspace/bundle.yaml)与 `apps/{workspace,filesystem,shell,skills}/` 同包交付。默认仅启用只读文件。应用列表使用 `string_list`，命令行以逗号分隔。布尔输入 `read_only` 和 `require_all_apps` 分别控制文件权限及是否等全部选中应用就绪后才首次发布。`delegation.settings` 固定子实例设置，写入权在文件应用中执行，工作区的聚合成员也按同一范围过滤。终端权限另行确认。

下例显式授予文件写入和当前账户的终端能力，并读取项目内的 Skills。直接使用 OI 时，无需安装 RA 或启用邀请签发。

```powershell
oic install ./workspace-bundle/bundle.yaml --set root=F:/Loom --set name=canfuu-windows --set apps=filesystem,shell,skills --set read_only=false
```

- 安装器读取通用字段，按清单位置解析包路径，收集并校验输入，展示实例、配置及申请范围。变量仅引用声明输入和获准的宿主信息。禁止执行自定义安装脚本。交互时只追问缺失的必要参数和确认事项。非交互模式缺参数或缺权限就返回可处理的错误。
- 上例准备四个包，只直接初始化一个 `workspace-manager`。`config` 的业务字段原样交付给 `workspace`。工作区管理 App 根据首次配置保存默认项目，向 OIC 申请三个实例，选择获准成员并申请[托管发布](service.md#managed-publication)。官方组合之外也能单独安装 `workspace`，在没有项目时提供管理入口。
- 第二个项目通过管理 Service 的 `create_workspace` 创建。即使删除原始交付目录或停用远程包管理入口，已正式安装的包仍能运行。停用或删除项目也不会因重启、重装或升级自动复活。详见[项目与实例](ra-workspaces.md)。

<a id="actions"></a>

## Registry OIApp 的 Action

下表中 `?` 表示可省略。[Registry 清单](../../../apps/registry/app.yaml)默认仅申请发布六个查询成员。`publish_package`、`publish_bundle` 和 `deprecate_package` 需单独发布和授权。搜索只返回摘要。

| Action | 参数 | 结果和作用 |
| --- | --- | --- |
| `search_packages` | `keyword, platform?, arch?, capability?` | 搜索包，列出来源、名称、版本和兼容范围。能力声明仅用于发现 |
| `get_package` | `name, version?` | 查看发布者、清单、输入、能力和所需权限 |
| `list_versions` | `name` | 列出版本、平台与废弃状态 |
| `resolve_package` | `name, version?, platform, arch` | 确定具体版本、产物引用、大小、摘要和可用取件方式 |
| `publish_package` | `manifest, artifact_ref` | 登记核验过的版本和平台产物，返回可追溯的发布记录 |
| `deprecate_package` | `name, version` | 标记指定版本废弃，保留历史身份 |
| `search_bundles` | `keyword` | 搜索可用安装组合 |
| `get_bundle` | `name, version?` | 获取清单、输入、包列表和初始化声明 |
| `publish_bundle` | `manifest` | 发布一版可解析的组合清单 |

<a id="oic-management"></a>

## 内置 `oic` 管理 App 的 Action

管理 Service 固定目标 Host。实际开放的 Action 取已登记成员、目标机策略、发布和调用授权的交集。不同 OIS 的配对分别核准，同一台机器的安装记录只有一份。输入不能切换 Host、代填审批人或提取凭据。配置、来源、安装和实例管理可分别授权。

| Action | 参数 | 结果和作用 |
| --- | --- | --- |
| `get_host` | 无 | 核对目标 Host、平台、架构和管理能力 |
| `get_config` | `section?` | 读取可见的脱敏配置与修订 |
| `update_config` | `patch, expected_revision` | 仅按可写字段和修订更新，说明是否需重启。不能借此放宽授权、改信任源或绕过实例归属 |
| `list_apps` | 无 | 列出已安装的包、版本和状态，区别于运行中的实例 |
| `inspect_app` | `name` | 查看安装来源、契约、配置要求、共享引用与故障 |
| `plan_install` | `source, sha256?, version?, inputs?, instance?, service?` | `inputs` 供 Bundle 使用，`instance`、`service` 供单包使用。预览变更、必要输入和权限差额，返回可核对的计划，未提交不启动实例 |
| `install_app` | `plan_id` | 复核原计划，在获准范围内安装、初始化并申请发布，返回分项状态和稳定引用 |
| `upgrade_app` | `name, source?, version?, sha256?, dry_run?, restart?` | `dry_run=true` 时可在原实例运行中[预览升级](cli.md#包分发与实例)，返回版本、摘要、宿主校验结果和需停止的实例。一般调用须先停止受影响的实例。本机或明确获准的设备管理员可用 `restart=true` 请求停机、升级和恢复运行。管理员须指定已核对的摘要。 |
| `uninstall_app` | `name` | 核对共享引用，仅卸载不再使用的内容 |
| `list_instances` | `package?` | 查看获准实例、管理主体、修订、就绪和登记状态 |
| `create_instance` | `package, name, config?` | 从已安装包创建独立实例，返回稳定身份 |
| `update_instance` | `instance_id, patch, expected_revision` | 校验归属及配置修订，报告变更和重启要求 |
| `start_instance` | `instance_id` | 启动已有实例，核对实际就绪、登记和发布状态 |
| `stop_instance` | `instance_id` | 停止实例，保留定义并报告登记失效 |
| `remove_instance` | `instance_id, cleanup_revision?` | 核对引用、移除已停止的实例，保留业务文件。设备管理员同时移除关联的直接子实例时须提交清单修订 |
| `list_registries` | 无 | 列出可见源、默认项和可用状态，空列表有效 |
| `add_registry` | `name, endpoint, credential_ref?` | 按源管理授权核实并配置源，凭据由宿主解析 |
| `remove_registry` | `name` | 解除源配置，保留已安装包及历史来源 |
| `search_packages` | `keyword, registry?, limit?, cursor?` | 在已配置的源搜索 App 与 Bundle。未配源时提示可选来源，本地或可信 URL 安装无须此步 |

## 谁确认，怎样重试

- **预览和提交。** 计划绑定目标 Host、可信来源、解析后的版本与摘要、输入、实例和授权范围。CLI 和远程入口都核对原计划。已有授权覆盖全部变更时可以直接提交，发生变化时返回差异，不能拿旧的确认执行新内容。请求关联和批准凭据由受信上下文携带。
- **安装和发布。** 只要求安装包时不自动启动。要求装好即用时，把创建或复用实例、启动、[私有托管发布](service.md#managed-publication)和指定主体可调用的成员纳入同一计划。`install_app(plan_id)` 按批准计划在宿主内按需执行 `create_instance`、`start_instance` 并代申请发布，调用方不必重复发起这些步骤。授权足够就自动办理，否则有权者可一次确认列出的差额。各方仍按实际身份和范围逐项核验，不能借安装权读取任意路径、改信任源、接管其他管理者的实例或给自己授权。
- **状态核对。** 安装、启动、登记、发布和调用授权分别记录结果。发布或授权待批时返回已完成项、待办和原因。补齐后从原记录继续，不重复安装或启动。实际登记、来源或所需范围偏离计划时暂停对应步骤，返回差异。
- **恢复和升级。** 按逻辑请求核对原进度，记录已确认的包与初始化实例。相同内容重复提交复用已完成项。同键异参拒绝，执行结果未知先查原记录。新版本先验证，再替换可用内容。升级不覆盖用户改过的业务配置。部分失败只清理本次新建且确认未被使用的内容。
- **移除。** 先说明仍在引用的实例和其他 Bundle。共享包保留，不能连带移除项目数据、用户创建的实例或其他发布者的 Service。停用某个源不等同于停止从该源安装的应用。

<a id="browser"></a>

## 现行联验示例 · Agent 在 Windows 安装 Browser

以下步骤只用于复查当前版本。目标按[新版安装验收](../goals/packages.md#windows)执行。

1. `canfuu-windows` 初始没有外部应用、工作区或 Registry。RA 已有获准的 Code Mode 执行器和该机的内置 `oic` 管理 Service。RA 在已选工具中用 `search_tools` 查找管理成员，经获准的 `code_exec` 用 `oic_get_host`、`oic_list_apps`、`oic_list_instances` 调用对应管理 Action，核对平台、安装和实例状态。直接用受信 HTTPS 来源和已确认的产物摘要调用 `plan_install`。验收使用带 Chromium 的 Windows [Browser 发行包](oiapps/browser.md)，在[现有清单](../../../apps/browser/app.yaml)基础上增加[可选 Service 声明](service.md#service-declaration)。目标机为 `app_config.browser.state_dir` 提供获准、已创建且服务账户可读写的专用绝对目录。
2. 计划包括安装、启动一个 Browser 实例、申请私有 Service 和仅向指定调用身份开放 `create_session`、`open_tab`。RA 在同次确认中列出当前 Agent 和 Session 的接入范围与别名 `browser`。预授权覆盖或有权者一次合并确认后执行 `install_app(plan_id)`。OIC 核实就绪并代申请，OIS 核准发布与访问，RA 更新该 Agent 的获准范围并只选入发起 Session，保留默认选择及其他 Session。无需手建 Service，不放开其他 Browser 成员。
3. RA 调用内置 `refresh_context({"scopes":["tools"]})` 后，在同一 Run 的下一次 ModelCall 用 `search_tools` 查到 `browser_create_session`、`browser_open_tab`。若有多个 Browser，按[目标规则](ra-workspaces.md#ra-selection)为两次调用指定同一个 `target`。经 Code Mode 调用前者取得临时浏览器的 `session_id`，交给后者并传 `url=https://github.com/`。核对实际目标 Host、实例、标签、最终 URL 和导航结果。浏览器会话与 RA Session 各自独立。未授权、刷新失败或结果未知均不能报告已打开。[Windows 联验](../goals/packages.md#windows)
