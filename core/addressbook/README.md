# Scream 服务发现与测试

节点通过 etcd 注册自己和本地 Service Actor。AddressBook 负责 Service Actor 的注册、寻址、权重和数量限制。Virtual Actor 只在本机注册，发送端可通过 [SetVirtualResolver](../../README.md#配置-virtual-actor-寻址) 指定目标节点。该回调不会影响 Service Actor。服务发现只需要 etcd。使用发布订阅的业务还要单独配置 Redis。

## 接入一个节点

下面的函数接收业务自己的 Actor 加载器和工厂，启动后等待退出信号。第二个节点可复用同一份配置，将节点 ID 改为 `node-b`，将服务地址换成第二台机器的地址。

```go
func run(loader core.IActorLoader, factory core.IActorFactory) error {
    n, err := node.NewProcess(
        core.NodeWithID("node-a"),
        core.NodeWithClusterID("game"),
        core.NodeWithEtcdEndpoints("10.0.0.11:2379", "10.0.0.12:2379"),
        core.NodeWithServiceInfo("10.0.0.21", 8080),
        core.NodeWithLoader(loader),
        core.NodeWithFactory(factory),
    )
    if err != nil {
        return err
    }
    if err := n.Init(); err != nil {
        var wg sync.WaitGroup
        n.System().Exit(&wg)
        wg.Wait()
        return err
    }
    n.WaitClose()
    return nil
}
```

| 参数 | 默认值 | 作用 |
| --- | --- | --- |
| `NodeWithID` | 必填 | 同一逻辑集群中每个在线节点使用不同 ID |
| `NodeWithEtcdEndpoints` | `127.0.0.1:2379` | 同一个 etcd 集群的一个或多个客户端地址，每个地址单独传入 |
| `NodeWithClusterID` | `default` | 逻辑集群的键前缀，同时隔离节点、Actor、权重和注册上限 |
| `NodeWithServiceInfo` | `127.0.0.1:0` | 注册给其他节点的 IP 和 gRPC 端口（`uint16`）。端口为 0 时不启动监听 |
| `NodeWithWeight` | `0` | 节点的初始负载，值越大越不容易被选中 |

`NodeWithPort` 和 `NodeWithServiceInfo` 都接收 `uint16` 端口。已有的 `int` 变量请先校验范围为 0 到 65535，再转换为 `uint16`，避免越界值被截断。

同一 etcd 集群的不同成员可以互相同步。各节点的地址列表可以不同，但必须指向同一个 etcd 集群。游戏一区和二区如果需要相互发现，应配置相同的 `ClusterID` 并确保节点和 Actor ID 不冲突。若要隔离两个区，则分别设置不同的 `ClusterID`。这个名称只划分键空间。

在同一台机器上测试时可以使用 `127.0.0.1` 和不同的 gRPC 端口。跨机器部署时，etcd 地址要能从各节点访问，注册的 gRPC 地址也要能被调用方访问。端口为 0 的节点仍会注册并参与低负载查询，但不能接收远程调用。Virtual Actor 的 `ResolveHash` 会排除这些节点。

## 注册、寻址与退出

1. `node.NewProcess` 在端口非零时先绑定 gRPC 端口，再通过 [3rd/etcd](../../3rd/etcd/README.md) 注册节点。端口被占用时不会发布节点。注册失败时会释放端口。节点进入地址簿时，业务 Actor 可能尚未完成初始化。兼容入口 `BuildProcessWithOption` 在创建失败时会 panic。
2. `n.Init()` 让业务 Loader 分配静态 Actor。运行时通过 `n.System().Loader(ty).WithID(id).Register(ctx)` 在节点 n 上显式注册。所有节点应使用一致的类型限制配置。
3. 注册事务校验节点租约、Actor ID、节点内唯一性和全局数量上限。并发更新发生冲突时重新读取记录。注销使用已存储的权重回退负载，不能注销其他节点的 Actor。
4. `Call` 和 `Send` 按 ID 命中本地时直接投递。`~` 先按类型查本地，未命中时与 `?` 一样读取类型索引和节点权重。通配符优先本节点，否则从权重最低的候选节点上选一个 Actor。远端只接收已选定的 ID。远程 `Send` 等待入队确认，不等待业务处理完成。
5. `GetLowWeightNodeForActor` 为新 Actor 选址。总负载等于初始权重加上当前 Actor 权重之和。负载相同的节点优先选择该类型实例更少的节点。选址只是查询，实际注册时还要检查数量上限。
6. 正常退出调用 `n.WaitClose()`，或手动调用 `n.System().Exit(&wg)` 后执行 `wg.Wait()`。地址簿通过 `Clear` 停止 Watch、释放本地缓存、撤销本节点租约并关闭客户端。关闭后查询返回 `etcd.ErrClosed`。

## 本地缓存与一致性

每个节点的 `AddressBook` 维护一份当前 `ClusterID` 的服务目录。它只保存节点信息和 Service Actor 的地址，不保存 Actor 对象、玩家数据或 Virtual Actor 路由。现有调用方无需额外配置。

| 查询 | 本地读取方式 |
| --- | --- |
| `GetByID` | 按 Actor ID 查地址，找不到返回 `ErrUnknownActor` |
| `GetByType` / `GetActorTypeCount` | 通过类型索引返回地址列表的副本或实例数，类型不存在时返回空列表或 0 |
| `GetWildcardActor` | 查看同类型的服务，优先本节点，其次选择负载最低的节点，同等条件下随机选一个实例 |
| `GetLowWeightNodeForActor` | 比较节点总权重，同权重时比较指定类型的实例数 |
| `ResolveHash` | 按 Virtual Actor ID 的哈希值对有监听地址的节点数取模，节点按 ID 排序。仅计算目标地址，不创建实例 |

这些查询命中和未命中时都只读内存。注册和注销仍由 etcd 事务校验所有权、租约、ID 冲突及数量限制。不要用缓存中的数量判断是否一定能注册成功。

1. **启动加载**　`Open` 注册节点后，通过一次只读事务读取 `nodes/` 和 `actors/`，在内存中按 Actor 类型建立索引。首次读取失败会清理本次注册并返回错误。
2. **持续同步**　假设快照版本为 `R`，从 `R + 1` 开始监听整个集群前缀。即便服务在快照读取与 Watch 建立之间注册，也能收到该变更。同一批事件在一把写锁下更新，查询看不到更新到一半的索引。
3. **本机与其他节点**　本机写事务成功后立即将结果写入缓存。用每个键的提交版本防止延迟事件覆盖新地址。其他节点通过 Watch 异步更新。例如 A 注册 `chat-1` 后，B 在收到事件前查询它仍可能得到 `ErrUnknownActor`。启动流程需要等待某个服务时，可以在截止时间内轮询地址是否已出现，再发送业务消息。
4. **中断与恢复**　暂时断线时客户端会尝试续接。若监听结束或历史版本已被压缩，地址簿会重新获取完整快照并整体替换，随后从新版本继续监听。重建期间保留之前的缓存，失败后退避重试。在此期间可能找不到新服务，也可能选到已下线的节点。业务调用需处理超时或目标不可用，避免盲目重发有副作用的消息。

## 如何查看注册信息

以 `game` 集群中的 `node-a` 和一个名为 `user-42` 的 `user` Actor 为例。每个路径段独立转义，ID 中的 `/` 会写成 `%2F`。

| etcd 键 | JSON 中的主要内容 |
| --- | --- |
| `/scream/game/nodes/node-a` | 节点地址、`total_weight`、各类型数量 `type_counts` |
| `/scream/game/actors/user-42` | Actor ID、类型、所属节点、服务地址、注册权重 |
| `/scream/game/types/user/user-42` | 事务校验全局数量上限使用的类型索引，值与 Actor 记录相同 |

有 `etcdctl` 时可在运行中查看或监听变更。

```bash
etcdctl --endpoints=10.0.0.11:2379 get /scream/game/ --prefix
etcdctl --endpoints=10.0.0.11:2379 watch /scream/game/ --prefix
```

两个 Actor 索引和节点负载在同一事务内更新。缓存只处理 `nodes/` 和 `actors/` 事件，避免重复处理 `types/` 中的同一份地址。不要手工删除单个索引或修改节点负载。

## 故障与迁移

- 节点突然宕机后，地址簿在收到删除事件前仍可能选中旧地址。详见 [etcd 故障处理待讨论事项](../../3rd/etcd/README.md#节点宕机后仍可能选中旧地址)。
- 节点和该节点的所有 Service Actor 记录共用一份自动续期的 5 秒租约。异常退出后由 etcd 在租约过期时回收，实际可见时间受服务端过期检查影响。进程重启遇到 `etcd.ErrAlreadyRegistered` 时，先确认旧进程已下线并等待租约释放。
- 注册、注销和单次快照读取默认最多等待 5 秒，调用方可通过更短的 context 截止时间提前取消。etcd 不可用时注册和注销可能失败。内存查询会检查 context 是否已取消，缓存没有固定的过期时间。
- 租约已经失效时，旧实例无法再更新同名节点的记录，写操作会返回 `addressbook.ErrLeaseLost`。当前实现不会自动重建已过期的注册。应退出旧实例并重新创建节点，重新注册需要恢复的动态 Actor。
- 同一集群的 Actor ID 冲突返回 `core.ErrActorRegisterRepeat`，数量超限返回 `addressbook.ErrTypeLimit`，查询不到目标返回 `addressbook.ErrUnknownActor`。可使用 `errors.Is` 判断。
- 切换前先准备 etcd，给所有需要互通的节点配置相同的逻辑集群名。旧版 Redis 地址簿与新版 etcd 地址簿互不可见，请安排同一发现范围内的节点一起切换，或独立部署一套新集群后切换流量。新进程通过重新注册建立索引。框架不会导入或删除 Redis 历史键。保留发布订阅所需的 Redis 配置和数据。

## 运行测试

在项目根目录执行。测试使用随机本地端口和临时数据目录，无需 Docker 或常驻服务。

```bash
go test -count=1 -v ./core/addressbook
go test -count=1 -v -run "TestEtcdRemoteRouting|TestExplicitServiceRegistration|TestHashVirtualResolver|TestRegisterWhileExiting|TestDiscoveryStartup" ./tests
go test -count=1 -timeout 150s ./3rd/etcd ./core/... ./tests/...
```

| 用例 | 验证内容 |
| --- | --- |
| `TestPickNode` | 空节点集合、最低权重和同权重下的类型数量比较 |
| `TestResolveHash` / `TestHashNodePortUpdates` | 节点排序、精确 ID 校验、端口边界和候选节点更新 |
| `TestAddressBookCachedLookups` | 后加入的节点立即读取已有地址，断开 etcd 后六类查询和未命中仍由本地处理 |
| `TestAddressBookWatchRecovery` | 快照和监听之间发生写入、历史压缩后重建、清理失效地址、恢复增量监听 |
| `TestAddressCacheRevisionOrdering` | 本机读写、延迟提交与旧快照、同一版本的多个变更、同 ID 变更类型 |
| `TestAddressBookLeaseExpiry` | 直接关闭客户端连接并停止续期，等待 etcd 自然回收节点和全部 Actor 索引 |
| `TestAddressBookLifecycle` | 集群隔离、路径转义、重复 ID、权重、按类型和 ID 查询、注销与下线 |
| `TestConcurrentRegistrationLimits` | 两节点同时申请最后一个名额时只有一个成功，节点内唯一限制独立生效 |
| `TestLostLeaseAndNodeReplacement` | 独立客户端撤销旧租约，检查所有关联键消失，同名节点接管后旧实例无法误删新记录 |
| `TestAddressBookValidation` | 非法输入和取消请求 |
| `TestEtcdRemoteRouting` | 首次远程 Send、按 ID 和通配符跨节点 Call、注销与退出后的查询 |
| `TestExplicitServiceRegistration` | 查询低负载节点后，在目标节点显式注册并保留指定 ID |
| `TestHashVirtualResolver` | 哈希路由、本地与跨节点投递、节点退出后重新计算目标 |
| `TestRegisterWhileExiting` | 两类 Actor 在本机完成退出后才允许复用 ID |
| `TestDiscoveryStartup` | 端口冲突不写入 etcd、节点 ID 冲突释放端口、错误配置 |

[地址簿测试](addressbook_test.go) 和[缓存测试](cache_test.go) 不初始化 Redis。[框架集成测试](../../tests/addressbook_test.go) 使用真实的本地 gRPC 连接。测试包内的 miniredis 供发布订阅相关用例使用。

可以单独对比同一条 Service Actor 记录的缓存命中与直接查询本机嵌入式 etcd 并解码 JSON 的耗时。基准测试只测地址查询，不包含 gRPC 业务调用。

```bash
go test -run '^$' -bench '^BenchmarkAddressBookGetByID$' -benchmem ./core/addressbook
```
