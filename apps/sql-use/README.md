# sql-use

每个实例使用独立的 SQLite 工作库。通过 OIC 加载 [app.yaml](app.yaml)，将 `execute` 发布为 Service 的 `work_sql`。使用 Python 3.11 以上，无需第三方包。管理员设置绝对路径、调用身份和权限，例如

```yaml
db: /srv/one/work.sqlite
allowed_callers:
  - service: personal
    identity: consumer:personal:OWNER_WORK
    rights: [read, write, create]
```

调用方只传一条 SQL 和按问号顺序排列的 JSON 标量数组。例子为 `{"sql":"UPDATE music SET stage=?, rev=rev+1 WHERE id=? AND rev=?","params":["ready","waltz",2]}`。执行方检查 `affected_rows`，为零时重读当前修订。写入和操作回执同事务提交。同一身份、服务、操作键、授权及参数重试得到原回执。需要当前读数时使用新操作键。读结果最多 500 行、约 256 KiB，`truncated` 表示需分页。禁止附加数据库、直接修改操作回执、事务控制和批量 SQL。

工作表保存事项状态、下一步和依据引用。乐谱正文由 Obsidian 的原稿维护者编辑。另一位获准成员按事项查到原稿引用和修订，再向 Obsidian 读取。发布成功与否按发布方回执另查。该库与 One、RA 及记忆各自的内部表隔离，访问控制以工作库为单位，不提供行级隔离。

在相邻的 loom-one 仓库运行 `python -B tests/workbench_e2e.py`，会在临时目录启动 OIS、OIC 和四个应用，验证重试、越界拒绝和协作读写。
