# Obsidian 原稿访问

[app.yaml](app.yaml) 由 OIC 加载，使用 Python 3.11 以上。Vault 为已有本机目录，操作回执库放在 Vault 外。不同读写范围分别配置实例。示例配置

```yaml
vault: /srv/one/vault
receipts: /srv/one/notes.sqlite
allowed_callers:
  - service: personal
    identity: consumer:personal:OWNER_WORK
    actions: [search_notes, read_note, create_note, update_note]
```

1. 配乐负责人用 `search_notes` 查找稿件。已有稿件用 `read_note` 取得正文、引用和整篇修订。只有确实没有原稿时才用 `create_note` 独占新建相对路径的 Markdown。
2. 用 `update_note` 带上 `ref`、`expected_revision` 和 `edit`。可按唯一标题限定章节后追加，或精确替换仅出现一次的片段。库中的其他作者已更新时先重新读取再合并。写操作使用临时文件和替换，工作进程按回执库串行化。同一提交键重试可查原结果。
3. 将返回的稳定引用和修订放到工作表。后续成员用原引用继续读稿，即使文件被移动。手工建立的旧文件在首次授权写入前仅有临时定位，写入后保存返回的新引用。复制出重复的文件头标识会拒绝定位，需要维护者消歧。

应用只读写普通 UTF-8 Markdown，单篇上限 192 KiB，跳过隐藏目录，拒绝链接与多硬链接。外部编辑器不受同一 SQLite 写锁保护，读后会再次核对修订，替换瞬间仍可能有竞争。正文落盘与回执库分属两种介质，异常中断时先用引用、修订与片段确认写入效果。验证入口见相邻 loom-one 的 `tests/workbench_e2e.py`。
