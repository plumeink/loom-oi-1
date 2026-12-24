# Loom OI 实例目录 App

在可以访问 OIS 管理地址的 OIC 上加载此 App。Windows 使用 `./build.ps1`，Linux 使用 `sh ./build.sh`，再执行 `oic --config <oic.yaml> load dist/loom-oi-<平台>/app.yaml`。构建需要 Go 1.26，运行包自带 worker。

OIC 发布实例后，管理员可在 OIS 只读目录 `GET /api/v1/instances` 查询引用。下方 `inst-directory` 和 `inst-skills` 均为示例，分别替换为本 App 和目标应用的实际实例引用。单独在 OIS 用 `instance_grants` 限定谁可以调用目录 App 的哪些操作。

```yaml
# 管理主机的 oic.yaml 节选
app_config:
  loom-oi:
    base_url: http://127.0.0.1:25220
    admin_token_file: /run/secrets/ois-admin
    allowed_callers:
      - instance_ref: inst-directory
        identity: consumer:inst-directory:CATALOG_TOKEN
        visible_instances: [inst-skills]
        hosts: [host-a]
        sources:
          - {channel: device-a, app: skills, action: list_skills}
          - {channel: device-a, app: skills, action: read_skill}
```

`base_url` 固定为 OIS 的 HTTP(S) 源地址。`admin_token_file` 是该 worker 所在主机的绝对路径，内容为 OIS 管理令牌。配置中的身份和实例引用必须与 OIS 传递的调用上下文同时匹配。修改启动 YAML 后重启 OIC。

| Action | 范围 |
| --- | --- |
| `list_hosts` | 查看 `hosts` 内的设备和在线状态。 |
| `list_apps` | 用 `host_id` 查看该设备上加载的应用。 |
| `list_actions` | 查看 `hosts` 与 `sources` 共同允许的操作、来源和参数。 |
| `list_instances` | 查看 `visible_instances` 中已发布实例的引用、来源和操作。 |
| `get_instance` | 用 `instance_ref` 查看单个可见实例及其操作定义。 |

目录 App 只发起读取请求，过滤上游管理授权配置与登记元数据。目录查看权限不会赋予目标操作的执行权限。实例由 OIC 上报，授权由 OIS 维护。
