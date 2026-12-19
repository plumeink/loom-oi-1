# 工作数据、文稿与记忆的接入契约

[目标](../../goal-shaping/current/work-data/design.md) · [配乐验收](../goals/work-data.md#music)

**实现范围。** [sql-use](../../../apps/sql-use/README.md) 支持本机 SQLite 工作库。[obsidian](../../../apps/obsidian/README.md) 读写本地 Vault。下文列完整目标，已实现的参数和限制以各自的清单与实测为准。现有 [Filesystem](oiapps/filesystem.md) 和 [File Store](oiapps/file-store.md) 沿用各自的契约。[memory-use](https://github.com/wyw-ai/memory-use/blob/main/docs/spec/README.md) 在独立仓库维护。五个应用按需组合，均可独立完成自身的读写。

## Agent 从哪里开始

| 当下要做的事 | 首选入口 | 以后怎样找回 |
| --- | --- | --- |
| 建立曲目表、筛选待交付项、更新进度 | `sql-use.execute`，可发布为 `work_sql` | 获准的工作库、表、稳定业务键与行修订 |
| 写创作说明，和人共同改稿 | `obsidian` 的搜索、读取、新建和更新 | Vault 范围内的持久 `ref`、实际采用的 `revision` 和章节 |
| 修改工程、读取草稿 | `filesystem` 的文件工具 | 工作区、绑定和相对路径。需要核实内容时还要有修订、摘要或版本库依据 |
| 保存供将来取用的音频 A | `file-store.put_file` | 真实上传回执中的完整 `file_ref`。取回后另查发送、接收或播放回执 |
| 只有“给动画配过一段像钟摆的音乐”这个线索 | `memory-use` 跨来源检索 | 候选经历、命中依据及仍可使用的材料。已知引用时直接访问来源 |

工具按真实 Service 成员发现。OIS 核对调用权限、身份与固定来源，OIC 托管对应实例。实例在执行点核对工作库、Vault、目录或存储范围。部署方可单独发布，也可将合适的成员纳入[工作区执行 Service](ra-workspaces.md)。工作区成员必须满足[该次目录与主体约束](workspace-directories.md)。需要跨会话共用工作库时显式绑定同一个受权实例，不能从 Session 专属目录推导共享权。

<a id="actions"></a>

## 发布哪些 Action

先选实例和成员，再按需要组合 Service。下面的名称指 App 清单里的动作。`work_sql` 是 One 采用的发布别名。其余成员的具体发布名由各 Service 决定，消费方以发现结果为准。没有跨 App 的统一读写或清理动作。

| 来源 | 适合一起发现的成员 | 发布时的边界 |
| --- | --- | --- |
| [filesystem 七项](oiapps/filesystem.md#七个-action) | 浏览和定位用 `list_directory`、`find_files`、`search_content`。读内容用 `read_file`、`view_image`。改文本用 `write_file`、`edit_file` | 选定 Workspace 的本机根。按岗位授权读写。按工作区角色装配时遵守该角色的完整成员约定，实例读写开关仍生效 |
| [file-store 四项](oiapps/file-store.md#四项-action) | 上传方用 `put_file`，恢复不确定的提交还需 `lookup_file`。取件方有引用时只需 `get_file`。浏览另授 `list_directory` | 同一逻辑存储、后端、Service 和消费身份内可组合不同 Host 的成员。存储维护方另按[原件维护契约](oiapps/file-store.md#retention)处理期限和回执，四项均不能删除原件 |
| [sql-use 一项](#sql-use) | `execute` 同时服务于查表、查询和更新 | 同一个动作名不能表达读写权限差异。为消费方配置实例权限上限，执行点按可信权限和实际语句核验 |
| [obsidian 四项](#obsidian) | `search_notes`、`read_note` 可独立给读者。撰稿者按需增加 `create_note`、`update_note` | 查找、读取、新建和改稿均限定在当前获准范围内。能写新稿不自动获得改旧稿的权限 |
| [memory-use 九项](https://github.com/wyw-ai/memory-use/blob/main/docs/spec/reference/integration.md#actions) | `search_memory`、`load_memory`、`list_recent`、`trace_memory` 负责查询。`record_experience` 登记，`submit_findings` 整理。`refresh_index`、`inspect_retention`、`apply_limits` 单独授权 | 外部独立 App。只需查询的 Agent 不绑定写入和维护成员。记忆中的材料引用不能替代提供方授权 |

**两个目录操作怎样选。** 同一 Service 内两个 `list_directory` 须分配不同的发布名。例如工作目录用 `project_list_directory`，参数 `{"path":"music"}`。原件库用 `archive_list_directory`，参数 `{"store_dir":"music"}`。前者返回本机根相对路径，后者返回 `store_path`，不能交叉使用。示例名不作为全局约定。

**工程和交付件怎样衔接。** 搜索文件或正文须检查 `status.complete`。`read_file` 返回 `revision=null` 时不能发起条件覆盖。`edit_file` 的每段旧文本都要在同一修订中唯一命中且互不重叠。音频由创作工具导出，上传方用指向同一文件的本机路径。遇到 `COMMIT_UNCONFIRMED` 时取错误详情的 `store_path` 做 `lookup_file`，核对完整 `expected_file_ref`。不匹配时停止。目标 Host 的 `get_file` 校验字节数和摘要后才会提交，`ALREADY_EXISTS` 时保留原文件。若消费身份不匹配，应由有权者安排交付，不能通过改填引用取得跨身份读取权。

<a id="spontaneous"></a>

### 个人回顾中的只读查询（联调目标）

沿用 `memory-use` 的 `search_memory`，由提供方发布[无主题取材契约](https://github.com/wyw-ai/memory-use/blob/main/docs/spec/reference/integration.md#spontaneous)。OIS 沿 Service 的有效可见范围把调用交给已绑定的实例，OIC 按原契约转发。不要在中间层加人物、主题、通配查询或默认工作区。只有当提供方契约已包含该模式，且本次受信身份、用途与范围允许时，才可调用 `focus.mode="spontaneous"`。模型传入的参数不能自行证明权限。

命中、空结果、未发布该模式、撤权和调用不可用分别保留依据。只读回忆不产生待办，不触发联系人订阅。展开文件、试听、邀请和发送各用原服务的有效权限、当前版本与操作回执。One 主对话走 One 宿主。无新素材、未连接场景或本次记忆查询失败时，[One 的个人窗口](https://github.com/wyw-ai/loom-one/blob/main/docs/spec/architecture/context.md#private-initiative)仍可运行。保持现有 Action 数量，无需提供独立的主动联系 App。

<a id="sql-use"></a>

## sql-use · Agent 自己组织工作表

**实例和授权。** 首版按 One 已有的[工作库设计](https://github.com/wyw-ai/loom-one/blob/main/docs/architecture/one-agent-tool-context.md)采用内嵌 SQLite。OIC 在常在线 Host 启动 worker，库文件保存在实例配置指定的持久目录。本机 `sql-use exec` 复用相同执行与限制逻辑。重启、换推理副本或换模型不换库。迁移 Host 须连同数据、身份和操作记录核验后切换。多机消费者通过同一服务访问，不能各自初始化同名空库。

- 每个实例绑定工作库与权限上限。读数据、写数据、创建表和视图分别核权。只读调用方不能通过语句副作用写入。仅有查询权限也不意味着可查看工作库里所有人的资料。无法可靠隔离的受众使用不同的库或受控视图，不能依靠模型自行拼接过滤条件。
- 允许在授权范围内查表结构、自建表和视图、读取及改写工作数据。执行器按实际访问对象和操作种类核验。禁止连接其他库、任意文件读写、加载扩展、修改执行器保护设置和访问内部操作记录。限制执行时间、结果行数、字节与存储占用。没有业务需要时不开放结构修改。
- `sql-use` 无权访问记忆内部表、RA 运行库或 One 的协调记录。工作表里写“已发送”不会触发发送，写“取消”不会取消一次唤醒。使用者可以用 Skill 约定事项摘要、最近动作或素材清单的结构，执行器不写死这些表。

### 唯一 Action

`execute(sql, params?)` 接收一条参数化 SQL。`sql` 是单条语句，`params` 是依次绑定到 `?` 的标量数组，省略即空。表名与列名由语句指定并受范围限制。拒绝多语句、手动跨调用事务或参数不匹配。`work_sql` 是可选发布别名，与原 Action 共享相同约束。

| 回执 | 语义 |
| --- | --- |
| `columns`、`rows` | 有序列名与逐行结果。没有结果集时返回空数组 |
| `affected_rows` | 实际影响的工作行数。条件更新为零时不能报告已写入，应重读确认缺行、已提交或修订冲突 |
| `truncated` | 结果是否截断。为真时不能当作全集，缩小范围或用稳定排序键续查 |
| 可信操作引用 | 由宿主关联原调用、实例、执行身份和已提交结果，供消重与事后复查。记录业务事实的来源仍是原 Event 或动作回执 |

例如配乐 Agent 需要自己的曲目表。以下每个元素是一次独立 `execute` 的参数，示例键和回执引用由消费方提供。实际工程和音频不塞进工作表。

```json
[
  {"sql":"CREATE TABLE tracks (track_key TEXT PRIMARY KEY, title TEXT NOT NULL, progress TEXT NOT NULL, receipt_ref TEXT, revision INTEGER NOT NULL)"},
  {"sql":"INSERT INTO tracks VALUES (?, ?, ?, ?, ?)","params":["track-42","钟摆旋律","待交付",null,1]},
  {"sql":"UPDATE tracks SET progress = ?, receipt_ref = ?, revision = revision + 1 WHERE track_key = ? AND revision = ?","params":["已交付","delivery-A","track-42",1]},
  {"sql":"SELECT title, progress, receipt_ref, revision FROM tracks WHERE track_key = ?","params":["track-42"]}
]
```

**并发和恢复。** 上例第三步只在收到实际交付回执后执行。近况和本次动作依据用同一条条件更新提交。需要保留完整历史时可用追加记录按稳定业务键去重。执行器在受保护的同库事务中提交写入与可核对结果。可信请求标识按身份和实例限定，同键同参数重投返回原结果，同键异参拒绝。重试必须重新核权。失联先按原操作核对，缺少原请求标识时只可按业务键查证，不凭结果未知再次写入。

**哪些行可以成为长期依据。** 有意长期引用的表应提供不复用的业务键与行修订。消费方记录来源身份与实际采用的版本。行号、查询位置和标题不能充当身份。行被改写、删除或表被重建时，除非保存了获准的历史内容或原回执，否则只可说明当前状态和历史缺口。普通临时表无须为记忆增加字段。

<a id="obsidian"></a>

## obsidian · 可共同维护的 Markdown 原稿

在能访问目标 Vault 的 Host 上运行，部署方绑定允许的 Vault、目录和操作。可复用文件读写实现。对外仍遵守笔记身份、条件写入和搜索范围。独立的 Filesystem Service 不应凭相同的物理路径获得私密 Vault 的访问权。只有 Vault 级隔离时，需保密的文稿放入单独授权的 Vault。

| Action | 输入和成功结果 |
| --- | --- |
| `search_notes(query, limit?)` | 搜索获准标题、正文或元数据，返回引用、身份是否持久、当前路径、标题与有限片段。先过滤再计数，结果截断时明确提示 |
| `read_note(ref, section?)` | 读全文或指定章节，返回实际 Markdown、引用、当前位置和整篇当前 `revision`。章节缺失或有歧义时请调用者重新定位 |
| `create_note(path, markdown)` | 在 Vault 内获准相对路径排他新建，返回持久 `ref`、实际路径和初始修订。同一目标只允许一次创建成功 |
| `update_note(ref, expected_revision, edit)` | 核实同一篇原稿和读到的整篇修订后，追加或局部替换。返回持久引用、实际路径和新修订。冲突时零写入 |

- `ref` 用于定位，`revision` 标识实际内容版本。引用不授予权限，路径只决定位置。同一 Vault 内改名或移动按持久身份找回。旧路径被占用时不可改写新占位者。重复身份、原稿删除、越界、撤权时停止并给出获准披露的原因。多份同题草稿不自动合并。
- 手写稿在取得持久身份前允许搜读，回执标明引用仅供定位。搜索和阅读不改原稿。首次获准续写时必须能核实文件连续性及修订，才可在同次写入建立持久身份。不能核实时重新定位。Vault 未就绪或离线时禁止在另一处创建同名替代稿。
- `edit` 选 `{"op":"append","markdown":"…"}` 或 `{"op":"replace","old":"…","new":"…"}`，均可带 `section` 缩小范围。替换须精确命中一处。检查身份、授权、修订与提交需具备条件写入保障，后端无法保证时只读。冲突先重读，再根据人和其他 Agent 的修改合并。响应丢失先核对原调用和原稿，不盲目追加。
- 路径由使用者或文档维护方按实际规则给出。One 按[文档共识](https://github.com/wyw-ai/loom-one/blob/main/docs/architecture/document-contract.md)选择既有原稿或通用落点，记录谁维护、哪步使用了哪个修订与章节、产出了什么。目录和索引可以有多个，原稿身份保持一份。当前四个动作不承诺读回历史全文，必要时由使用方在当时保留获准副本或可读历史引用。

### 一次读改怎样交接

`query`、`section`、`path` 使用非空字符串。`limit` 是正整数，省略时采用实例的搜索预算。`search_notes` 返回 `items[]` 和 `truncated`，每项含 `ref, persistent, path, title, snippet`。命中多个同名稿时结合已绑定的引用和正文辨认。搜索未查全不能据此宣称原稿不存在。`read_note` 返回 `ref, persistent, path, markdown, revision`。新建和更新成功返回 `ref, path, revision`。`ref` 和 `revision` 均为不透明字符串，原样传回。`persistent=false` 时仅本次核实文件所用的定位有效。

配乐 Session 已确认创作笔记，读到第 7 版后追加一条编曲说明。以下为两次调用的业务参数和简化回执。已有章节才能指定 `section`。写入时只把新内容放进 `edit`，章节之外的正文保持不动。

```json
[
  {
    "action": "read_note",
    "input": {"ref":"note-42","section":"对白与节奏"},
    "output": {"ref":"note-42","persistent":true,"path":"创作/钟摆旋律.md","revision":"r7","markdown":"对白前停两拍。"}
  },
  {
    "action": "update_note",
    "input": {"ref":"note-42","expected_revision":"r7","edit":{"op":"append","section":"对白与节奏","markdown":"\n第二段也留出两拍。"}},
    "output": {"ref":"note-42","path":"创作/钟摆旋律.md","revision":"r8"}
  }
]
```

如果有人抢先改到另一修订，本次返回修订冲突，不能报告 `r8` 或直接换上新修订号重试。接手者先读同一引用，确认对方已经写过的部分再决定是否补写。若配乐采用的是 `r7`，之后续写成功也不能改变实际采用记录。

## 一次操作如何成为以后可查询的依据

1. **先完成实际工作。** 各应用分别提交，返回原调用和结果。生成音频、上传音频、把音频交给收件人、在直播间实际播放分别有独立的依据。`file_ref` 包含 `store`、`file_id`、`size_bytes`、`sha256`。同名本地文件、工程路径或单独的摘要不能替代完整引用。
2. **由获准接入方归集。** One 从 RA 执行记录和 OI 回执核对实际操作者、动作发生时间、目标、结果、使用范围与材料引用。按原来源和操作消重，先登记近期线索。背景抽取和 Dreaming 后续补充联系。只交付获准字段，不发送整库、整篇私稿或每次查询的全文。普通读写无需模型另调记忆工具。无 One 时各 App 仍可单独使用。
3. **局部失败只补缺的一步。** 工作表已提交而笔记离线时保留进度。登记经历失败时沿回执补登，不能重放写表、改稿、发送或播放。若上传状态未知，按 File Store 契约以预定的唯一 `store_path` 核对提交结果。重试和后续版本各自遵守原件不可覆盖的规则。
4. **回忆与使用分开核验。** 先按当前受众查可用关联，需要原件时在同一获准存储、Service 和消费身份范围校验取回，隔离暂存到未占用的同机目标。播放方也须获准读取该文件并单独核对可公开的版本、渠道和受众。撤权、原件到期或摘要失配时停止取用，按来源更新索引与可用状态。独立获准保留的认识可继续使用，不能靠缓存还原受限内容。
5. **让新证据回到原经历。** 修订后的文稿、另存音频和新的播放回执各有新依据。接入方可关联同一作品，保留当时的版本和后来的判断差异。跨来源的联想、衰退与证据修正见 [memory-use 的接入约定](https://github.com/wyw-ai/memory-use/blob/main/docs/spec/architecture/one-integration.md#work-data)。

**临期整理。** 获准维护方用 `list_expiring` 核对提供方记录，按材料引用向 `memory-use` 的 `inspect_retention` 查依赖。获准续留时以实际回执更新登记。已到期或撤读时先限制访问，各保管方分别提供受影响的原件、转写、截图、索引与缓存的处置回执。`apply_limits` 只核销提供方、请求、对象、修订与范围均吻合的结果。恢复时先核对最新限制，不能用一张原件清理回执声称所有副本和认识都已消失。
