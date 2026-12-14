# Code Mode · 临时执行与程序发布

**执行契约。** [应用说明](../../../apps/code-mode/README.md)和[设备集成测试](../../../internal/integration/code_mode_device_test.go)记录 OI 侧支持范围。跨仓授权和调用按本文联验。 官方 `code-mode` OIApp 提供受限 Lua 执行器。调用者可以临时组合多项工具，也可以把同一段代码保存为有版本的程序，发布成普通 Action。两种方式共用执行器和子调用记录。已发布程序可以独立于创作它的 Agent 和 Session 使用。

[交付验收](../goals/host-events.md#code-mode-tests) · [实例动态登记](app-events.md#dynamic-actions) · [受限委托](ois-access.md#delegation) · [RA 接入](https://github.com/wyw-ai/loom-remote-agent/blob/main/docs/spec/architecture/oi-integration.md#code-mode)

## 一段代码的两种用法

例如一次对照两份文件，调用方给出 `left` 和 `right` 两个相对路径。程序使用工具名 `docs_read_file`，并按输入顺序返回两个读取结果。

```lua
return tools.parallel({
  { id = "docs_read_file", args = { path = input.left } },
  { id = "docs_read_file", args = { path = input.right } }
})
```

- **临时执行。** RA 的 `code_exec` 把代码和输入交给选定的 `code-mode` 实例执行一次。工具名从当前 Run 的可用目录解析。两个读取请求都属于这次调用，结束后不能再用这份委托。其他 OI 客户端也能在各自获得的范围内调用 `execute`，没有委托或独立授权时只能做纯计算。
- **保存并复用。** 将代码、输入输出契约和说明保存为程序 `read_pair`。发布前明确绑定 `docs_read_file` 到获准的 `project-docs.read_file` 及其固定来源，核验可读范围和结果去向。程序在自己的实例上登记为 `read_pair`。若 OIS 将它发布到 `utilities`，其他获准调用者只需调用 `utilities.read_pair`，传入两个路径。原 Session 即使已经结束，也无需再次提交源码。

第二种用法保留代码里的名字，依赖由程序版本显式绑定。程序的依赖声明记录工具名对应的 Service 成员、预期来源及可用范围。实际授权由有权管理依赖的主体另行授予，单靠修改声明无法取得权限。临时别名、Session 私有目录、凭据和一次性的批准都不能随代码保存为长期权限。依赖未落实时可以保存草稿，不能激活该版本。

<a id="actions"></a>

## 提供哪些 Action

下表列出[应用清单](../../../apps/code-mode/app.yaml)中的业务参数，`?` 表示可省略。身份、委托、调用标识和期限走可信调用上下文。跨部署的调用身份按[接入协议](ois-access.md#actor-identity)推进。

| Action 与参数 | 行为和结果 |
| --- | --- |
| `execute(code, input?)` | 运行一次，返回结果或可核对的执行状态。保留执行记录，不自动创建程序。 |
| `list_programs(query?, cursor?)` | 分页查找可见程序，区分最新保存修订、当前登记修订和对外可用状态。 |
| `get_program(id, revision?)` | 读取指定修订的代码、说明、契约和依赖声明。省略修订时读取最新保存版本，并标明生效版本。 |
| `save_program(id, code, schema, description, dependencies?, expected_revision?)` | 首次保存创建程序，后续保存产生不可变修订。可通过 `dependencies` 声明依赖，以 `expected_revision` 指定编辑依据。若编辑依据的版本已过期，返回冲突并保留已保存版本。 |
| `test_program(id, revision?, input?, mocks?)` | 开始时固定待测修订，校验输入、执行并检查输出，返回修订和子调用记录。默认使用模拟结果或明确获准的只读能力，遇到未模拟的写操作停止并报告。 |
| `publish_program(id, revision)` | 核验发布权、指定修订、依赖和执行授权，将该程序登记为本实例的 Action。返回实际登记状态和来源，另列 Service 发布情况。 |
| `unpublish_program(id)` | 停止该程序的新调用，撤回实例登记，保留草稿、历史和执行记录。 |
| `delete_program(id)` | 删除已下线程序。仍在提供服务或有在途执行时返回原因。保留核对旧调用所需的身份和修订记录。 |
| `list_executions(program_id?, cursor?)` | 在可见范围内分页核对程序各次执行的修订、状态、子调用和结果引用。临时执行沿原 OI 调用查询。 |

使用已发布的某一项能力，只需要对应的 Service 成员权限。读取源码、管理程序、执行任意代码以及查看执行详情分别授权。取消与查询单次执行优先沿用 OI 对原调用的操作。

<a id="publication"></a>

## 从保存到对外可用

```mermaid
sequenceDiagram
    participant Author as 程序作者
    participant App as code-mode 实例
    participant Host as 本机 OIC
    participant OIS as OIS 登记与发布
    participant Client as 其他调用者
    Note over Author,App: 省略管理 Action 的常规 OI 转发
    Author->>App: save_program 保存 read_pair
    App-->>Author: 修订 r1，尚未登记
    Author->>App: test_program 使用测试输入
    App-->>Author: r1 的结果与调用记录
    Author->>App: publish_program 指定 r1
    App->>Host: 声明本实例的 Action、契约与修订
    Host->>OIS: 核验后更新实例登记
    OIS-->>Host: 确认有效登记 r1
    Host-->>App: 回传登记状态
    App-->>Author: 已登记，列出实际发布状态
    OIS->>OIS: 按 Service 配置和授权开放成员
    Client->>OIS: 调用 utilities.read_pair
    OIS->>Host: 绑定实例、Action 与 r1
    Host->>App: 执行 r1，使用已绑定依赖
    App-->>Host: 交回结果
    Host-->>OIS: 沿原调用回复
    OIS-->>Client: 返回获准的结果
```

1. **程序归实例管理。** `code-mode` 持久保存程序、版本、发布意图与执行记录。保存 r2 不影响正在服务的 r1。测试期间再次保存也不改变本次测试对象。回滚可以重新发布已有修订，仍须重新核验授权。
2. **登记由宿主核实。** OIC 校验动态 Action 并上报，OIS 确认有效登记。未获确认时只报告待确认或失败，可按原发布请求核对。重连核对最后生效和期望的修订，禁止把最新草稿当成已发布版本。
3. **对外开放由 OIS 决定。** Service 可事先配置。登记匹配已有发布策略时可以自动生效，缺少发布关系时只在实例目录可见。示例中 `read_pair` 是经核验的 Action 名，外部别名由 Service 配置决定。OIS 保存绑定与访问规则，源码留在应用内。HTTP、MCP、原生接入与其他 OIApp 都按同一成员调用。
4. **按执行绑定切换版本。** 已受理的请求固定程序修订和依赖，后续请求按有效登记与预期绑定核对。旧请求重投只核对旧执行。要求旧修订却已无法使用时返回绑定失效，不能切到同名新实现。下线先阻止新执行，单独跟踪在途结果。撤权立即约束尚未派发的步骤。

<a id="execution"></a>

## 执行时可以做什么

- **隔离。** 只接受 Lua 源码和结构化输入，限制内存、指令数、总期限、输出大小、并发、子调用次数与嵌套深度。脚本没有原生文件、网络、进程、动态加载或凭据接口。拒绝递归执行环。临时脚本可以调用同一实例上另一个获准的程序 Action。若没有可用执行槽，按[嵌套调用边界](../architecture/host-events.md)报告繁忙或超时，不能让父子调用无限互等。执行器位置由部署与调用授权决定。
- **工具。** `tools.call(id, args)` 等待实际结果，`tools.parallel(list)` 分别登记子请求并按输入位置归位。`tools.search` 和 `tools.describe` 只能查询本次允许的工具。JSON 编解码、受限日志和限时等待为候选辅助函数。具体函数签名与限额待联调。
- **身份。** 临时执行遵循[受限委托](ois-access.md#delegation)。已发布程序使用可单独撤销的执行身份及核准依赖。调用者还须获准使用该程序和接收相应结果。依赖的参数、资源范围与输出必须受约束，不能借任意工具名或路径扩大权限。需要额外批准时必须取得有效批准。
- **等待与收尾。** 等待子结果时挂起这次执行，worker、OIC 与 OIS 继续收包。记录父调用、程序修订或临时代码摘要、各子请求及其实际绑定和终态。并行部分失败要能核对已经生效的步骤。取消时停止派发新步骤，向在途请求传递取消并核对各自结果。
- **恢复。** 同一请求重投查原记录。进程丢失时先核实子调用，只有存在可验证的继续位置和对应状态才允许接续。没有恢复依据时报告中断或结果未知，保留已完成结果。不得用重跑整段代码的方式确认一次可能已执行的写入。
