# Code Mode OIApp

OIC 运行这个独立进程。调用者把短程序交给 `execute`，或调用已发布的程序 Action。每次执行只看见本次委托的目录，子调用沿原请求回到负责授权和派发的宿主。调用者无须持有包管理权限。

## 构建和接入

运行 `cargo test --locked` 和 `cargo build --release --locked`。将构建的 `loom-code-mode` 与 [app.yaml](app.yaml) 放在同一目录。Windows 可使用 RA 打包脚本生成含 `.exe` 后缀的清单。先用 `oic install <app.yaml>` 安装，再用 `oic run code-mode --set state_dir=<持久目录>` 启动。不同实例使用不同的目录，每个目录只交给一个活动进程。

由 OIS 为执行器所在通道启用 `delegate_actions: [code-mode.execute]` 并发布 `execute`。向作者另行开放程序管理 Action。以 [真实设备集成测试](../../internal/integration/code_mode_device_test.go) 为例，调用方只获得 `read_pair`，看不到 `save_program`。向调用方授权后再刷新工具目录。

## 程序接口

`input` 是调用输入。`tools.search` 和 `tools.describe` 查询委托目录，`tools.call` 调用单项。`tools.parallel` 只接受一个数组，包含 1 到 16 项，按输入顺序返回结果。传入多个参数、稀疏数组或混用命名字段会在派发前报错。下面的两个名称必须来自本次目录。

```lua
local results = tools.parallel({
  {id="local_read_file", args={path=input.first}},
  {id="local_read_file", args={path=input.second}}
})
return results
```

沙箱只开放 [sandbox.rs](src/sandbox.rs) 列出的 Lua 函数。源码上限为 65,536 字节，每次执行最多发起 64 个子调用，每批并发最多 16 个。Lua 钩子检查指令预算、取消信号和 90 秒时限。对外部已经产生的副作用，调用者需要按原请求核对。

## 从草稿到发布

1. `save_program` 保存代码、输入 schema、说明和依赖，返回不可变修订。用 `get_program` 和 `list_programs` 查看。
2. `test_program` 使用模拟依赖试跑。`publish_program` 指定修订后刷新实例的 Action 清单。OIS 单独核对 Service 发布范围和调用权。
3. `list_executions` 查看执行与子调用记录。进程在执行中退出时保留未核实的状态，避免重复写入。
4. 用 `unpublish_program` 下架，再用 `delete_program` 退役。已受理的执行保留原修订。断点、重放和修订切换见 [worker 测试](tests/worker.rs)。
