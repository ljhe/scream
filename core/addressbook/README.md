# Scream 服务发现与测试

节点通过 etcd 注册自己和本地 Service Actor。下文的 Actor 索引、权重和数量限制均适用于 Service Actor。Virtual Actor 只在本机注册，详见[类别与寻址策略](../../README.md#service-actor-与-virtual-actor)。服务发现只需要 etcd。使用发布订阅的业务还要单独配置 Redis。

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
| `NodeWithServiceInfo` | `127.0.0.1:0` | 注册给其他节点的 IP 和 gRPC 端口。端口为 0 时不启动监听 |
| `NodeWithWeight` | `0` | 节点的初始负载，值越大越不容易被选中 |

同一 etcd 集群的不同成员可以互相同步。各节点的地址列表可以不同，但必须指向同一个 etcd 集群。游戏一区和二区如果需要相互发现，应配置相同的 `ClusterID` 并确保节点和 Actor ID 不冲突。若要隔离两个区，则分别设置不同的 `ClusterID`。这个名称只划分键空间。

在同一台机器上测试时可以使用 `127.0.0.1` 和不同的 gRPC 端口。跨机器部署时，etcd 地址要能从各节点访问，注册的 gRPC 地址也要能被调用方访问。端口为 0 的节点仍会注册，远程调用它的 Actor 会返回缺少监听端口的错误。参与跨节点动态选址时请为每个候选节点开启监听。

## 注册、寻址与退出

1. `node.NewProcess` 使用 [3rd/etcd](../../3rd/etcd/README.md) 创建独立客户端并注册节点。没有 Actor 的节点也能参与选址。端口监听失败会撤销刚注册的节点。兼容入口 `BuildProcessWithOption` 在创建失败时会 panic。
2. `n.Init()` 让业务 Loader 分配静态 Actor。动态 Actor 通过 `n.System().Loader(ty).WithID(id).Register(ctx)` 注册。所有节点应使用一致的类型限制配置。
3. 注册事务校验节点租约、Actor ID、节点内唯一性和全局数量上限。并发更新发生冲突时重新读取记录。注销使用已存储的权重回退负载，不能注销其他节点的 Actor。
4. `Call` 和 `Send` 按 ID 命中本地时直接投递。`~` 先按类型查本地，未命中时与 `?` 一样读取类型索引和节点权重。通配符优先本节点，否则从权重最低的候选节点上选一个 Actor。远端只接收已选定的 ID。远程 `Send` 等待入队确认，不等待业务处理完成。
5. `GetLowWeightNodeForActor` 为新 Actor 选址。总负载等于初始权重加上当前 Actor 权重之和。负载相同的节点优先选择该类型实例更少的节点。选址只是查询，实际注册时还要检查数量上限。
6. 正常退出调用 `n.WaitClose()`，或手动调用 `n.System().Exit(&wg)` 后执行 `wg.Wait()`。地址簿通过 `Clear` 撤销本节点租约并关闭客户端。无需逐条遍历其他节点的记录。

## 如何查看注册信息

以 `game` 集群中的 `node-a` 和一个名为 `user-42` 的 `user` Actor 为例。每个路径段独立转义，ID 中的 `/` 会写成 `%2F`。

| etcd 键 | JSON 中的主要内容 |
| --- | --- |
| `/scream/game/nodes/node-a` | 节点地址、`total_weight`、各类型数量 `type_counts` |
| `/scream/game/actors/user-42` | Actor ID、类型、所属节点、服务地址、注册权重 |
| `/scream/game/types/user/user-42` | 按类型查询的 Actor 地址和权重 |

有 `etcdctl` 时可在运行中查看或监听变更。

```bash
etcdctl --endpoints=10.0.0.11:2379 get /scream/game/ --prefix
etcdctl --endpoints=10.0.0.11:2379 watch /scream/game/ --prefix
```

两个 Actor 索引和节点负载在同一事务内更新。地址簿直接读取 etcd，按 ID 查询只读一个键，按类型查询只读取相应前缀。通配符通过只读事务获取同一版本下的类型索引和节点列表。不要手工删除单个索引或修改节点负载。

## 故障与迁移

- 节点和所有 Actor 记录共用一份自动续期的 10 秒租约。异常退出后由 etcd 在租约过期时回收，实际可见时间受服务端过期检查影响。进程重启遇到 `etcd.ErrAlreadyRegistered` 时，先确认旧进程已下线并等待租约释放。
- 地址簿读写默认最多等待 5 秒，调用方可通过更短的 context 截止时间提前取消。etcd 不可用时需要查询地址簿的操作会返回错误。精确 ID 和 `~` 的本地命中不依赖 etcd。
- 租约已经失效时，旧实例无法再更新同名节点的记录，写操作会返回 `addressbook.ErrLeaseLost`。当前实现不会自动重建已过期的注册。应退出旧实例并重新创建节点，重新注册需要恢复的动态 Actor。
- 同一集群的 Actor ID 冲突返回 `core.ErrActorRegisterRepeat`，数量超限返回 `addressbook.ErrTypeLimit`，查询不到目标返回 `addressbook.ErrUnknownActor`。可使用 `errors.Is` 判断。
- 切换前先准备 etcd，给所有需要互通的节点配置相同的逻辑集群名。旧版 Redis 地址簿与新版 etcd 地址簿互不可见，请安排同一发现范围内的节点一起切换，或独立部署一套新集群后切换流量。新进程通过重新注册建立索引。框架不会导入或删除 Redis 历史键。保留发布订阅所需的 Redis 配置和数据。

## 运行测试

在项目根目录执行。测试使用随机本地端口和临时数据目录，无需 Docker 或常驻服务。

```bash
go test -count=1 -v ./core/addressbook
go test -count=1 -v -run "TestEtcdRemoteRouting|TestDynamicPicker|TestDiscoveryStartup" ./tests
go test -count=1 -timeout 150s ./3rd/etcd ./core/... ./tests/...
```

| 用例 | 验证内容 |
| --- | --- |
| `TestPickNode` | 空节点集合、最低权重和同权重下的类型数量比较 |
| `TestAddressBookLeaseExpiry` | 直接关闭客户端连接并停止续期，等待 etcd 自然回收节点和全部 Actor 索引 |
| `TestAddressBookLifecycle` | 集群隔离、路径转义、重复 ID、权重、按类型和 ID 查询、注销与下线 |
| `TestConcurrentRegistrationLimits` | 两节点同时申请最后一个名额时只有一个成功，节点内唯一限制独立生效 |
| `TestLostLeaseAndNodeReplacement` | 独立客户端撤销旧租约，检查所有关联键消失，同名节点接管后旧实例无法误删新记录 |
| `TestAddressBookValidation` | 非法输入和取消请求 |
| `TestEtcdRemoteRouting` | 首次远程 Send、按 ID 和通配符跨节点 Call、注销与退出后的查询 |
| `TestDynamicPicker` | 两个节点负载不同时动态 Actor 实际落到低负载节点 |
| `TestDiscoveryStartup` | 监听失败回滚、节点 ID 冲突和错误配置 |

[地址簿测试](addressbook_test.go) 不初始化 Redis。[框架集成测试](../../tests/addressbook_test.go) 使用真实的本地 gRPC 连接。测试包内的 miniredis 供发布订阅相关用例使用。
