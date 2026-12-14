# etcd 服务发现模块

该模块封装 etcd v3 客户端，提供服务注册、注销和前缀监听。每个 `ServiceDiscovery` 实例独立拥有客户端、租约续期和 watch 生命周期，不使用包级默认实例。

模块测试会在当前 Go 进程中启动 embedded etcd，不需要安装 Docker 或单独启动 etcd 服务。

## 创建与关闭客户端

```go
sd, err := etcd.NewServiceDiscovery("127.0.0.1:2379")
if err != nil {
    return err
}
defer sd.Close()
```

每次调用 `NewServiceDiscovery` 都会创建独立客户端，因此同一进程可以连接多个 etcd 集群。调用 `Close` 会停止 watch 和租约续期，撤销该实例创建的租约并关闭客户端。传入空地址或对已关闭的实例继续操作会返回错误。

## 注册与注销

```go
ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
defer cancel()

err = sd.RegisterServiceContext(ctx, "services/game/node-1", `{"address":"127.0.0.1:9000"}`)
if err != nil {
    return err
}

err = sd.DelServices(ctx, "services/game/node-1")
```

注册使用默认 10 秒租约并在客户端存活期间自动续期。相同 key 已存在时通过 etcd 事务检测并返回 `ErrAlreadyRegistered`。删除不存在的 key 时返回 `ErrKeyNotFound`。显式删除会停止并撤销该 key 的租约；调用 `Close` 会停止续期并撤销剩余租约。

`RegisterService` 是便捷方法，内部使用 5 秒操作超时。需要控制操作期限时使用 `RegisterServiceContext`。`DelServices` 和 `Watch` 使用调用方传入的 context。

## 内存中的服务表

`Discover` 先读取前缀下已有的 key，再持续把后续的写入和删除同步到进程内存。之后用 `Service`、`Services`、`ServicesByPrefix` 读取，不再每次访问 etcd。

把 `*etcd.ServiceDiscovery` 嵌进自己的结构体后，外层结构体直接拥有注册、注销、发现和查询方法：

```go
type Node struct {
    *etcd.ServiceDiscovery
}

node, err := etcd.NewServiceDiscovery("127.0.0.1:2379")
if err != nil {
    return err
}
defer node.Close()

host := &Node{ServiceDiscovery: node}
err = host.Discover(ctx, "services/game/")
value, ok := host.Service("services/game/node-1")
```

本进程通过 `RegisterServiceContext` 注册的 key 会立刻进入内存。`DelServices` 和租约结束后会从内存删除。`Close` 停止监听和续期。

## 监听变化

`Watch` 会持续阻塞，直到 context 取消或 etcd 返回错误。回调收到完整 key 和 value；删除事件的 value 为空。用 context 控制监听生命周期：

```go
watchCtx, stop := context.WithCancel(context.Background())
defer stop()

err = sd.Watch(watchCtx, "services/game/", func(key string, value []byte) {
    fmt.Printf("service changed: %s %s\n", key, value)
})
```

## 测试

运行模块测试：

```text
go test -v ./3rd/etcd
```

测试启动随机本地端口上的 embedded etcd，并使用独立临时数据目录。它验证注册、重复 key 保护、租约续期、watch 的新增和删除事件、删除不存在 key、空输入校验、多个独立客户端及关闭清理。测试结束后自动关闭服务并清理数据，无需 Docker、外部 etcd 或手动 Ctrl+C。

竞态检查：

```text
go test -race ./3rd/etcd
```
