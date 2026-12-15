# Computer Use 截图与受控设备

默认只开放原有截图能力，`list_surfaces` 返回空列表。在实例配置中显式指定 `action_surface` 后，可使用以下设备。运行目录需独占，`output_root/control` 只保存已使用的操作号摘要，重启后不会接受已登记操作的重试。请将输出根目录限制在可信的本机服务账户内。

| 配置 | 观察和控制 |
| --- | --- |
| `sandbox` | 16 × 8 的虚拟画面，目标亮度 220，光标 110，重叠 255。仅模拟 `w a s d` 的单键短按，每次移动一格。不会影响真实桌面。 |
| `sandbox-vision` | 96 × 48 的虚拟灰度画面。每个执行号拥有独立的模拟状态，每次取样推进一帧。角色图案会移动、遮挡、重叠，镜头会偏移和缩放。虚拟 `w a s d` 改变位置，`q` 触发六帧冷却，冷却中设备拒绝再次触发。 |
| `sandbox-desktop` | 72 × 40 的共享虚拟桌面。时钟独立推进，可并行旁观，输入由单一操作独占。支持短按、双键组合、相对鼠标移动和单击。 |
| `desktop-readonly` | 明确授权后读取 Windows 桌面并采样为 64 × 36 灰度图。仅接受无 `input_step` 权限的执行授权，禁止真实桌面输入。 |

除列出设备外，持续执行要求 OIC 附带活跃的执行授权。`capture_surface` 返回短时 `frame_ref` 和 `layout_rev`，`input_step` 只接受同意图下最新且 250 毫秒内的画面、下一个步骤号及批准按键。设备按单步和整次最早期限独立松键。重复提交最后一步可查当前回执，异参和乱序均拒绝。`stop_input` 封住原号并释放，`get_input_state` 核实实际回执。参见 [持续程序示例](../code-mode/README.md)。

所有模拟设备均禁用独立的 Windows 截图入口。程序可以看到像素样本、焦点、帧序号、帧对应的步骤和布局修订，不能向设备索取目标身份、坐标、危险区域或技能剩余时间。使用 [视觉示教与跟随](../code-mode/README.md#视觉示教与跟随) 复查控制器收到的每帧及实际按键。线上请将单次截图和持续操作分开授权，模拟设备试验只发布后者的四个成员。

## 共享虚拟桌面

以下 OIC 配置配合 [OIS 策略](../../docs/spec/reference/ois-access.md#ois-怎样限定本机派发和持续执行) 和[桌面示例](../code-mode/examples/desktop-select.lua) 使用。输出根目录须预先创建。从首次成功观察开始，时钟和事件独立于控制器运行。可省略事件列表。每个事件延迟必须递增且在 1 到 60000 毫秒之间。

```yaml
app_config:
  computer-use:
    output_root: 'C:\oi\sandbox'
    action_surface: sandbox-desktop
    sandbox_events:
      - {after_ms: 800, event: relayout}
      - {after_ms: 3200, event: blur}
```

* `relayout` 改变控件位置、增加布局修订并释放旧输入。旧帧随即失效。失焦 `blur` 或人工接管 `takeover` 会在设备内终止输入操作，即使程序卡住也会生效。恢复焦点 `focus` 后须用新操作号重新取得控制。
* `input_step` 可指定 `keys: ["w", "d"]` 和相对位移 `move: {dx: -2, dy: 2}`。按键不得冲突，位移每轴不能超过授权上限或 16 像素。单击使用单独一步 `click: left`，不可与按键或位移混合。所有输入须给出 `duration_ms`，设备按授权期限独立释放。
* `get_input_state` 只返回本操作的输入和释放情况。程序可用 `frame_seq` 与 `observed_after_step` 核对新帧，用下一帧的像素验证点击效果。只读观察者不会取得输入权，也不会打断已有控制。

## 单次截图

`computer-use.screenshot({})` 在 Windows 11 x64 的当前交互会话中采集整个虚拟桌面，每次调用在配置的输出根下生成新的 PNG。返回值中的 `path` 是根相对路径，`width` 和 `height` 是原图的像素尺寸。

## 部署

在 Windows 上使用 Go 1.26 或更高版本构建：

```powershell
./build.ps1
```

将 `app.yaml` 和 `runtime/oiapp-computer-use.exe` 一同部署到 Host A，使用能访问当前用户交互桌面的 OIC 加载。为 OIC 配置已存在且运行账户可写的绝对路径：

```yaml
app_config:
  computer-use:
    output_root: 'C:\oi\exchange'
```

worker 在根内建立 `captures` 目录。Action 的输入为 `{}`，一次成功调用返回类似以下结果。

```json
{"path":"captures/EXAMPLE.png","width":2560,"height":1600}
```

将 File Store 的本机读取根也配置为该目录的父根（示例中的 `C:\oi\exchange`）。Agent 可以直接将 `path` 传给该 Host 的 `file-store.put_file`，随后用文件引用读回到另一位置，调用 `filesystem.view_image` 验收实际画面。桌面可能包含用户数据，部署方通过 OIS 的发布范围和操作系统目录权限控制访问及原件保留时间。

未连接、已锁定或无法访问当前输入桌面时，采集可能返回 `CAPTURE_FAILED`。屏幕抓取使用 Windows GDI，受系统保护的画面内容由 Windows 决定。worker 同时处理一项采集，忙时返回 `CAPACITY_EXCEEDED`。单次原图的虚拟桌面上限为 64 Mi 像素。
