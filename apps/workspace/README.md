# Workspace OIApp

Workspace 管理 Host 上的项目定义、实例选择、修订和重试回执。官方 [workspace](app.yaml) 通过 [Bundle](../../scripts/workspace/bundle.yaml) 取得限定目录和包的实例管理权，向 OIC 申请项目成员。OIS 将管理 Service 与各项目执行 Service 分别发布和授权。没有项目时仍可使用管理入口。

**目录策略。** 共享项目使用固定目录。办公项目可按可信 Session、Agent 或用户分配独立目录。当前支持按次限定目录的包是 Filesystem。管理器会拒绝把 Shell、Skills 和未声明该协议的包加入独立项目。普通文件调用使用相对路径，归档单独确认，WebDAV 可选。详见[配置与授权](../../docs/spec/reference/workspace-directories.md#setup)和[验收](../../docs/spec/goals/ra-workspaces.md#directory-acceptance)。

## 安装和启动

设备已有邀请时，可从独立发行目录执行 `oic --config <配置路径> join --invite <邀请文件> --bundle ./workspace-bundle/bundle.yaml`。普通配对和手动安装仍可直接使用。默认只启用 Filesystem 读取，追加 `--set apps=filesystem,shell,skills` 可选择终端与项目技能，确认允许文件写入再追加 `--set read_only=false`。Shell 拥有进程账户权限。

在仓库根目录构建本机或目标平台的包。Linux 示例在输出目录中还包含 Dockerfile 和 [容器配置](../../scripts/workspace/oic.yaml)。macOS 使用 `--os darwin --arch arm64` 或 `--arch amd64`，Windows 使用 `--os windows --arch amd64`，仅在允许终端时需要 PowerShell 7。跨平台复制到 Unix 时需保留可执行位。

```sh
python scripts/build-workspace.py --os linux --arch amd64 --out ./dist/oi
```

把整个输出目录复制到 Host，进入该目录。已有 OIS 连接时跳过第一步。先创建要使用的工作目录，按实际地址、路径和项目名称执行。可在安装命令末尾追加 `--dry-run` 预览。

```sh
./oic connect https://ois.example.org
./oic install ./workspace-bundle/bundle.yaml --set root=/srv/projects --set name=devbox
./oic packages
./oic apps
```

例如 Windows 在发行目录运行 `./oic.exe install ./workspace-bundle/bundle.yaml --set root=F:/Loom --set name=canfuu-windows`。首次接入须由 OIS 管理员核准设备。安装成功后还需检查[成员发布和访问范围](../../docs/spec/reference/ra-workspaces.md)，允许安装包不会自动获得项目文件访问权。添加成员时需要安装包、委托范围和项目设置三者一致。

## 存量 workspace_manager 配置核查

下列配置与包路径登记仅适用于[原有内置加载方式](../../docs/spec/reference/ra-workspaces.md#legacy)，新装走上面的 Bundle 流程。核对已有 `oic.yaml` 时，将 Host、通道和地址替换为已在 OIS 配置的值。先在 Host 建好环境根目录。相对配置路径以 `oic.yaml` 所在目录为基准。通道连接凭据从进程环境读取。

```yaml
version: 1
host: {id: devbox, name: Devbox}
channel: {id: devbox}
ois: {url: "http://127.0.0.1:25100", credential_env: OI_CHANNEL_TOKEN}
state_dir: ./state/oic
workspace_manager:
  environments: {projects: /srv/projects}
  packages:
    filesystem: apps/filesystem/app.yaml
    shell: apps/shell/app.yaml
    skills: apps/skills/app.yaml
  default: {name: local, alias: local, environment: projects, directory: local, apps: [filesystem, shell, skills]}
app_config:
  filesystem: {read_only: false}
  skills: {home: /home/agent}
```

```sh
./oic --config oic.yaml start
./oic --config oic.yaml packages
./oic --config oic.yaml apps
```

- 缺省 `workspace_manager` 时沿用原来的固定 App 加载方式。启用后，管理 App 与所选实例由 OIC 自动登记，无需对它们执行 `load`。普通固定 App 仍可独立加载。
- `default` 可省略。配置后仅首次初始化创建一次，停止或删除后不会在重启时重新创建。项目数据和 `state_dir` 都需持久保存。容器默认路径分别为 `/workspace` 和 `/var/lib/loom-oic`。保护状态目录，避免把它放入可编辑的项目目录。
- 升级原来自动生成的项目时，可在 `workspace_manager` 下设置 `legacy_project: default`，并让初始项目继续指向原实际目录。只有该初始项目携带匹配旧 Host、通道和根目录的证明，OIS 还会核对保存的旧发布记录。移动目录或重新创建后不继承旧绑定。
- `filesystem.root`、`shell.default_cwd`、`skills.workspace` 由 OIC 按选中的项目分别设置。Filesystem 默认只读。Skills 如果已指定 `allowed_callers`，需在本机明确设置 `allow_managed_workspaces: true` 才能用于托管工作区。
- `directory` 为环境根下的相对路径，省略时使用环境根。管理端无法指定其他根、命令行或凭据。不同工作区应选择不同目录才能分开存放文件。Shell 会校验初始工作目录，命令进程仍继承所在账户或容器的权限。需要系统级隔离时请分别部署受限账户或容器。

### 存量模式下的其他包

将已审查的完整包解压到 Host 上固定的受信位置。已有的普通 App 清单增加以下声明后，worker 需要实际接受 `config.project_root` 并将发布的操作约束到项目范围内。

```yaml
workspace:
  version: "1"
  root_field: project_root
  actions: [lookup, describe]
```

Host 管理员可以在本地安装包，随后在管理入口刷新可选 App 列表。安装仅持久登记清单位置，不启动单例。清单与可执行文件必须一起保留。

```sh
./oic --config oic.yaml install /opt/oi/lookup/app.yaml
./oic --config oic.yaml packages
./oic --config oic.yaml uninstall lookup
```

`uninstall` 仅撤销本机安装记录。仍有工作区选择该包时无法撤销，包括已停止的工作区。`workspace_manager.packages` 中明确配置的包由 Host 配置维护，禁止通过安装命令替换。以上操作仅在 OIC 本机管理接口上开放。

## 调用和核对

在 OIS 为调用者分别授予所需的管理权或项目执行权。经 `GET /api/v1/consumer/services` 发现 `loom.workspace.manager.v1`，使用该 Service 实际公布的成员名调用 `POST /api/v1/exec`。管理授权与执行授权独立。

| Action | 输入与结果 |
| --- | --- |
| `list_available_apps` | 可选 `environment`。返回 `environments`、可选 `apps` 及无法加载的包和原因 `errors`。 |
| `create_workspace` | 传入 `{"name":"项目 A","alias":"project-a","environment":"projects","directory":"a","apps":["filesystem","shell","skills"]}`。保存返回的 `workspace_id` 和 `revision`。 |
| `list_workspaces` | 可传 `limit` 与上页的 `next_cursor` 作为 `cursor`，读取 `workspaces`。 |
| `get_workspace` | 用 `workspace_id` 查询管理状态、各实例、实际 Action 和错误。 |
| `update_workspace` | 用 `workspace_id`、当前 `revision` 和 `changes` 修改配置。`changes.apps` 是完整的期望列表。修订冲突时重新查询。 |
| `start_workspace` | 用 `workspace_id` 启动或重试失败实例。仍然有效的 worker 会复用。 |
| `stop_workspace` | 用 `workspace_id` 停止接收新调用，释放实例，保留定义和文件。 |
| `delete_workspace` | 用 `workspace_id` 撤销实例和定义，保留项目文件和已装包。 |

写操作重试时沿用原幂等键和参数。管理结果中的 `desired_state` 表示已保存的意图，`status` 和 `instances` 反映实际启动情况。`partial` 表示部分可用，可按 `error` 修复后再启动。OIS 的消费者目录显示调用者实际有权使用的执行 Service 和发布修订。管理配置修订与执行发布修订须分别核对。
