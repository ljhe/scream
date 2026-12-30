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

## 查询注册信息

使用 `sd.KV.Get` 直接读取 etcd。传入完整的 key 可以查询单条记录，传入前缀并添加 `clientv3.WithPrefix()` 可以列出该前缀下的全部记录。

```go
resp, err := sd.KV.Get(ctx, "services/game/", clientv3.WithPrefix())
if err != nil {
    return err
}
for _, kv := range resp.Kvs {
    fmt.Printf("%s %s\n", kv.Key, kv.Value)
}
```

## 监听变化

`Watch` 会持续阻塞，直到 context 取消或 etcd 返回错误。回调收到完整 key 和 value；删除事件的 value 为空。用 context 控制监听生命周期：

```go
watchCtx, stop := context.WithCancel(context.Background())
defer stop()

err = sd.Watch(watchCtx, "services/game/", func(key string, value []byte) {
    fmt.Printf("service changed: %s %s\n", key, value)
})
```

## 框架中的使用方式

业务代码通过 `node.NewProcess` 和 `core.NodeWithEtcdEndpoints` 设置地址。框架给每个节点创建独立客户端，退出时统一关闭。详情见 [地址簿与多节点测试](../../core/addressbook/README.md)。

- `NewServiceDiscoveryWithEndpoints(addrs ...string)` 支持同一 etcd 集群的多个客户端地址。`NewServiceDiscovery(addr)` 保留单地址用法。
- `RegisterWithLease(ctx, key, value)` 返回由当前实例续期的租约 ID。地址簿用 `clientv3.WithLease(id)` 把节点和 Actor 的关联键挂在同一租约下，避免为每个 Actor 单独续期。
- `CloseContext(ctx)` 用传入的截止时间限制撤租，最长等待 5 秒。无论撤租是否成功，客户端都会关闭。已失效的租约按已清理处理。
- 仅注册节点键时使用上述租约接口。Actor 索引和权重通过 `KV.Txn` 更新。框架的 [AddressBook](../../core/addressbook/README.md#本地缓存与一致性) 通过只读事务加载快照，再使用 `sd.Cli.Watch` 从下一版本同步变更。日常寻址使用各节点自己的缓存。

请通过节点的 `System().Unregister` 注销 Actor。直接调用 `DelServices` 删除节点注册键会撤销该键关联的整个租约，影响同一租约上的所有记录。

## 节点宕机后仍可能选中旧地址

正常退出时，节点会主动撤销租约。突然宕机后，节点无法主动撤租，也无法继续续租。etcd 在租约过期后才会删除节点及其 Service Actor 记录，其他节点收到 Watch 删除事件后才会清理本地地址簿。默认租约为 10 秒，从宕机到缓存清理的实际时间还取决于最后一次续租、etcd 的过期检查和 Watch 同步延迟。

**当前影响**　从宕机到缓存清理期间，`Call` 和 `Send` 仍可能选中失效地址。即使主动查询 etcd，租约过期前也可能读到同一地址。gRPC 调用失败后，框架会把错误返回给调用方，后续请求仍可能选中该节点。

**待评估的方案**　是否为远程调用设置默认超时，在连续连接失败后暂时避开该节点，以及如何判断节点已经恢复。一次调用失败不足以确认节点宕机，也不能确定业务是否已执行。若考虑重新选址并重试，还需明确哪些请求具备幂等性或去重保障。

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
