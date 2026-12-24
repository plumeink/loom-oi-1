# 嵌入式 OIC SDK · Go

使用 Go 1.25 的宿主可直接导入 `github.com/wyw-ai/loom-oi/sdk/oic`。独立 OIC 也使用这个包与 OIS 建立 WS/WSS 连接。宿主保留自己的状态、凭据来源、授权和处理函数。无需启动本地守护进程或提供 worker 清单。通过 Core 接入可参考 [Rust SDK](../rust/README.md)。

## 在已有进程中提供 Action

示例假设 OIS 已配置逻辑通道，预期的 Host ID 与接入凭据都已确认。管理员已将此通道的 `bridge.echo` 发布到 `echo` Service 并单独授予调用权。示例只在获准的 Service 上回显输入。正式部署还应按业务要求校验调用主体及输入。

```go
package main

import (
    "context"
    "errors"
    "log"
    "os"
    "os/signal"

    "github.com/wyw-ai/loom-oi/sdk/oic"
)

func main() {
    ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
    defer stop()
    cfg := oic.Config{
        URL: os.Getenv("OIS_URL"), InstanceID: os.Getenv("OIS_INSTANCE_ID"),
        HostID: os.Getenv("HOST_ID"), ChannelID: os.Getenv("OIS_CHANNEL_ID"),
        CAFile: os.Getenv("OIS_CA_FILE"),
        Credential: func(context.Context) (string, error) {
            return os.Getenv("OIC_TOKEN"), nil
        },
        OnDisconnect: func(err error) { log.Print(err) },
    }
    if cfg.InstanceID == "" { log.Fatal("missing OIS_INSTANCE_ID") }
    err := oic.Run(ctx, cfg, func(ctx context.Context, s *oic.Session) error {
        apps := []oic.AppInfo{{
            App: "bridge", Ready: true,
            Actions: []oic.ActionInfo{{
                Name: "echo", Ready: true, Revision: "v1",
                InputSchema: map[string]any{"type": "object"},
            }},
        }}
        handlers := oic.Handlers{Invoke: func(ctx context.Context, f oic.Frame) oic.Frame {
            if f.Context.InstanceRef != "echo" || f.App != "bridge" || f.Action != "echo" {
                return oic.Failure("ACCESS_DENIED", "unexpected binding")
            }
            return oic.Result(f.Input)
        }}
        if err := s.Register(oic.HostInfo{ID: cfg.HostID}, apps, nil); err != nil {
            return err
        }
        return s.Serve(ctx, handlers)
    })
    if err != nil && !errors.Is(err, context.Canceled) { log.Fatal(err) }
}
```

## 连接、授权和恢复

- 每个 OIS 独立运行 `Run`。生产连接使用 HTTPS 或 WSS 并核实 `InstanceID`。SDK 先核对部署身份，再向宿主索取本次连接的凭据。`Dial` 只建立单次连接。每条连接运行一个 `Serve` 读取循环。
- `Register` 发送完整快照，传入空应用列表撤回登记。可通过第三个参数接收 `registered` 回执。回调在读取循环内运行，应立即返回。宿主通过缓冲通道或另一个 goroutine 在回执后发起请求。实际发布结果见 `PublishedApps`，消费授权仍由 OIS 单独核验。
- 处理函数可并发执行。`Invoke` 读取 `f.Context.AccessIdentity`、`InstanceRef` 和修订信息，按本地权限处理。`Event` 应核实订阅、目标实例和 worker 身份，接收持久化后再答复。`Serve` 关联回执并通过处理函数的 `ctx` 传递取消。已经发生的操作仍需按幂等键对账。
- `Call` 指定已授权的本机 App、请求 ID、目标 Service 与 Action、已确认的 `Source` 以及适用的绑定修订。`Publish` 使用稳定事件 ID。`Subscribe(ctx, app, worker, id, service, event, cursor)` 的最后一项传 `""` 从当前开始，传已落盘的游标从该点之后补投。重试同一次登记沿用 worker 和请求 ID，`Unsubscribe` 使用收到的 `subscription_id`。消费方按 `EventID` 去重，落盘后确认，按 `PreviousCursor` 连续推进 `Cursor`。详见[运行时订阅](../../docs/spec/reference/app-events.md#worker-delivery)。
- 重连会重新协商并再次进入 `Run` 回调。宿主重新登记当前快照，确认后恢复订阅。SDK 不会重放已发出的业务请求。出现 `CALL_RESULT_UNKNOWN` 时先根据原请求 ID 核实实际结果。

[真实 OIS 联验](../../internal/integration/sdk_go_test.go)覆盖 WSS 登记、主动调用、来源变化、事件收发、取消订阅和撤回。可在仓库根目录运行 `go test ./sdk/oic ./internal/integration -run 'TestEmbeddedGoOIC|TestReconnectDoesNotReplay|TestDeploymentMismatchBlocksCredential'`。
