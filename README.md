# Scream

Scream 是一个基于 **Actor 模型** 的分布式运行时框架（仍在积极开发中）。它将业务逻辑封装为 Actor，通过消息驱动执行，并支持单节点内通信与跨节点 gRPC 路由。

---

## 核心概念

### Node 与 System（sys）

框架中最常用的入口是 **Node**（接口 `core.INode`），具体由 `process` 结构体实现（`core/node/process_impl.go`）。

**命名说明**：

| 术语 | 位置 | 含义 |
|------|------|------|
| **Node** | `core/node.go` | 对外抽象：`INode`、`NodeParm`、`NodeWith*` |
| **process** | `core/node/process_impl.go` | `INode` 的内部实现 |
| **Node（地址簿）** | `core/addressbook` | etcd 节点注册、Actor 寻址与负载选址 |

```
┌─────────────────────────────────────┐
│  process (implement INode)          │
│  ├── NodeParm                       │
│  │   ID / IP / Port / Weight        │
│  │   Loader / Factory               │
│  │   EtcdEndpoints / ClusterID      │
│  └── sys (ISystem)                  │
│      ├── Actor                      │
│      ├── AddressBook (etcd)         │
│      ├── gRPC Client / Acceptor     │
│      └── Pub/Sub                    │
└─────────────────────────────────────┘
```

| 层级 | 类型 | 职责 |
|------|------|------|
| **Node** | `core.INode` | 节点生命周期：配置、`Init()`、监听信号、`WaitClose()` |
| **System** | `core.ISystem` | Actor 运行时：`Register`、`Call`、`Send`、地址簿、消息路由 |

典型用法：

```go
nod, err := node.NewProcess(
    core.NodeWithID("node-1"),
    core.NodeWithClusterID("game"),
    core.NodeWithEtcdEndpoints("127.0.0.1:2379"),
    core.NodeWithServiceInfo("127.0.0.1", 8080),
    core.NodeWithLoader(loader),
    core.NodeWithFactory(factory),
)
if err != nil {
    return err
}
if err := nod.Init(); err != nil {
    var wg sync.WaitGroup
    nod.System().Exit(&wg)
    wg.Wait()
    return err
}
nod.WaitClose()
return nil
```

**关系总结**：`INode` 是对外接口，`process` 是其具体实现，`sys` 是 process 内部的运行时引擎；业务代码通过 `nod.System()` 访问运行时能力。

---

### Actor

Actor 是框架的基本执行单元：

- 每个 Actor 有唯一 **ID** 和 **Type**
- 通过 **Event** 注册消息处理器（`OnEvent`）
- 拥有独立的消息队列，**同一 Actor 内消息串行处理**
- 不同 Actor 之间可并行

```go
func (a *myActor) Init(ctx context.Context) {
    a.OnEvent("ping", func(ctx core.ActorContext) core.IChain {
        return &actor.DefaultChain{
            Handler: func(w *msg.Wrapper) error {
                // 处理消息
                return nil
            },
        }
    })
}
```

---

### Service Actor 与 Virtual Actor

在创建节点前，给工厂中的 `core.ActorConstructor` 设置 `Kind`。节点启动时按 `Name` 读取类别，发送端和接收端应配置一致。未声明的类型按 Service 路由。`Dynamic` 仍由 Loader 用于控制启动时是否创建实例。

| 类别 | 注册与注销 | 寻址方式 |
| --- | --- | --- |
| `core.ActorKindService`（零值） | AddressBook 维护 etcd 索引、节点权重和数量限制 | 固定走服务寻址。精确 ID 优先本地，未命中查地址簿，支持 `?` 和 `~` |
| `core.ActorKindVirtual` | 只维护本地实例，不计入 etcd 节点权重 | 仅接受精确 ID。默认只查本机，缺失返回 `addressbook.ErrUnknownActor`。跨节点寻址使用 `SetVirtualResolver` |

```go
playerType := &core.ActorConstructor{
    Name:        "player",
    Kind:        core.ActorKindVirtual,
    Dynamic:     true,
    Constructor: newPlayer,
}
```

#### 创建与注册

节点启动时，`n.Init()` 调用 `Loader.AssignToNode`。示例 Loader 会跳过 `Dynamic: true` 的类型。运行期间，两类 Actor 都可以在目标节点显式注册。

```go
// 在负责 player-42 的节点上执行
player, err := sys.Loader("player").WithID("player-42").Register(ctx)
if err != nil {
    return err
}
log.InfoF("registered player %s", player.ID())
```

`Register` 在当前节点同步创建实例并保留指定 ID。原先调用 `Picker()` 的业务需要先确定目标节点，再在该节点上调用 `Register`。仅替换方法名会把实例注册到调用方所在节点。

同一节点的所有类别共用 ID 空间，建议使用 `player-42` 等带类型前缀的 ID。空白 ID 和路由符号 `?`、`~`、`#`、`*` 不能用于注册。注销时，旧实例的 `Exit` 返回前，在本机注册同一 ID 会得到 `core.ErrActorRegisterRepeat`。

Virtual 不支持 `NodeUnique` 和 `GlobalQuantityLimit`，目前也没有跨节点唯一性保证、自动激活或空闲回收。节点自身仍使用 etcd 注册。

#### 配置 Virtual Actor 寻址

在发送节点调用 `sys.SetVirtualResolver(resolver)`。同一个回调处理该节点发出的所有 Virtual Actor 请求，可按 `req.ActorType` 和 `req.ActorID` 选择目标节点。Service Actor 始终使用框架内置的本地查询和 AddressBook。

下面的示例假设只有玩家一种 Virtual Actor，且玩家实例都已经注册在 game-b 上。

```go
func routePlayers(ctx context.Context, req core.RouteRequest) (core.AddressInfo, error) {
    return core.AddressInfo{Node: "game-b", Ip: "10.0.0.12", Port: 8080}, nil
}

func configureRouting(sys core.ISystem) error {
    return sys.SetVirtualResolver(routePlayers)
}
```

- 调用 `sys.SetVirtualResolver(nil)` 恢复仅本机寻址。切换只影响后续的 `Call` 和 `Send`，不会迁移实例或改变注册方式。已开始寻址的请求可继续使用原策略。
- 自定义策略优先于本地命中，可并发执行。返回 `core.AddressInfo{Node: req.NodeID}` 表示投递到本机。远程目标需要节点 ID、IP 和端口。框架会补齐原请求的 Actor ID，接收端只按指定 ID 和类型投递。
- 策略返回错误时直接向调用方返回，不回退到本地或 etcd。自行实现 `core.ISystem` 时需要提供 `SetVirtualResolver(core.Resolver) error`。

#### Virtual Actor 普通哈希寻址

在每个发送节点上启用内置策略，业务层继续使用原有的 `Call` 和 `Send`。

```go
sys := n.System()
if err := sys.SetVirtualResolver(sys.AddressBook().ResolveHash); err != nil {
    return err
}
```

地址簿按 NodeID 字典序维护候选列表。候选包括同一集群中 IP 非空、gRPC 端口非零的所有节点，不区分节点角色或负载。列表随快照和 Watch 更新。每次寻址只在本机计算 `xxhash.Sum64String(ActorID) % 节点数`，没有候选时返回 `addressbook.ErrNoRoutableNode`。所有候选节点都应能运行该类型的 Virtual Actor。

创建实例前可用 `sys.AddressBook().ResolveHash(ctx, core.RouteRequest{ActorID: id, ActorType: ty})` 获取目标节点，在该节点显式注册。策略只决定投递目标，不会创建或迁移 Actor。节点增减时大量 ID 可能重新映射，Watch 同步期间各节点的结果也可能不同。

如果目标节点上没有指定 ID 的实例，本地和跨节点的 `Call`、`Send` 都可以用 `errors.Is(err, addressbook.ErrUnknownActor)` 判断。这个错误只说明当前目标没有该实例，其他节点上仍可能有旧实例。

### Call 与 Send

| 方法 | 语义 | 是否阻塞调用方 | 是否有响应 |
|------|------|----------------|------------|
| **Call** | 同步 RPC | 是（等待处理完成或超时，默认 5s） | 有，写入 `msg.Wrapper` |
| **Send** | 异步投递 | 等待入队确认，跨节点时包含 gRPC 往返，不等业务处理完成 | 无业务响应 |

**Send 适用场景**：触发耗时操作、发送通知、不关心返回结果。

**Call 适用场景**：需要返回值、或必须等待处理完成。

以下路由符号仅适用于 Service Actor，定义见 `def/system_def.go`。

| 符号 | 含义 |
|------|------|
| `?` (`SymbolWildcard`) | 在地址簿中优先选本节点的同类 Actor，否则从低权重节点中选择 |
| `~` (`SymbolLocalFirst`) | 先查本地运行中的 Actor，未命中再查 AddressBook 的本地缓存 |
| `#` (`SymbolGroup`) | 分组符号预留，尚未实现组投递 |
| `*` (`SymbolAll`) | 广播符号预留，尚未实现广播 |

---

### AddressBook（地址簿）

[服务发现与测试指南](core/addressbook/README.md) 介绍了多节点配置、键结构、异常下线和迁移步骤。

- 每个节点使用独立的 etcd 客户端。默认连接 `127.0.0.1:2379`，逻辑集群名为 `default`。需要互相发现的节点应连接同一个 etcd 集群并使用相同的 `ClusterID`。
- 节点创建时注册并自动续租。Service Actor 的 ID 索引、类型索引和节点负载在同一事务中更新。退出时撤销本节点租约，进程异常退出后由 etcd 回收。
- 每个 AddressBook 启动时从 etcd 获取一次节点和 Service Actor 快照，之后用 Watch 同步变更。按 ID、类型、数量、通配符和负载查询都读本地缓存，未命中也不会逐次访问 etcd。
- 本节点注册或注销成功后可立即查到结果，其他节点会有短暂的同步延迟。连接中断时缓存可能保留已下线的地址，恢复流程见[地址簿本地缓存](core/addressbook/README.md#本地缓存与一致性)。
- Service Actor 的精确 ID 命中本地时直接投递。跨节点调用通过 AddressBook 获取地址，再经 gRPC 投递。跨机器部署请将示例中的两个回环地址分别换成可达的 etcd 地址和本机对外服务 IP。
- `GetLowWeightNodeForActor` 只返回候选节点。总权重为节点初始权重加已注册 Service Actor 权重之和。优先选择总权重低的节点，同权重时优先选择该类型实例较少的节点。
- 服务发现不读写 Redis。使用 `Pub`、`Sub` 等 Redis Streams 功能时仍需配置 Redis。

---

## 项目结构

```
scream/
├── core/                   # 框架核心
│   ├── node.go             # INode 接口、NodeParm、NodeWith* 配置
│   ├── node/               # Node 实现与 System
│   │   ├── process_impl.go # process 结构体，实现 INode
│   │   ├── system_impl.go  # NormalSystem，实现 ISystem
│   │   └── system_acceptor.go
│   ├── actor/              # Actor 运行时、消息链、定时器
│   └── addressbook/        # etcd 地址簿与选址
├── router/                 # 消息路由、gRPC proto
├── lib/                    # 基础设施
│   ├── grpc/               # gRPC 客户端/服务端
│   ├── pubsub/             # 发布订阅
│   ├── span/               # 链路追踪
│   └── tracer/             # Jaeger 集成
├── 3rd/                    # 第三方封装
│   ├── log/                # Zap 日志
│   ├── redis/              # Redis 客户端
│   └── etcd/               # etcd 客户端与租约管理
├── def/                    # 全局常量与定义
├── tests/                  # 集成测试
│   └── mock/               # Mock Actor 与 Loader
├── config/                 # 配置
└── utils/                  # 工具函数
```

---

## 快速开始

### 环境要求

- Go 1.24.1 或更高版本
- 运行节点需要可访问的 etcd v3。仅使用服务发现和 gRPC 时无需启动 Redis。

### 运行测试

```bash
go test -count=1 -timeout 150s ./3rd/etcd ./core/... ./tests/...
```

测试会在本机随机端口启动嵌入式 etcd，使用独立临时目录。集成测试的 `TestMain` 初始化日志、Mock Factory、Loader 和供发布订阅使用的 miniredis。无需安装 Docker、etcd 或 Redis。

### 编写一个简单测试

```go
// 放在 tests 包中，newTestNode 会启动 etcd 并注册清理函数
func TestExample(t *testing.T) {
    nod := newTestNode(t,
        core.NodeWithID("test-1"),
        core.NodeWithLoader(loader),
        core.NodeWithFactory(factory),
    )
    require.NoError(t, nod.Init())
    _, err := nod.System().Loader("mockc").WithID("worker").Register(t.Context())
    require.NoError(t, err)

    m := msg.NewBuilder(t.Context()).Build()
    require.NoError(t, nod.System().Call("worker", "mockc", "ping", m))
    require.Equal(t, "pong", msg.GetResCustomField[string](m, "pong"))
}
```

---

## 日志配置

日志基于 [Uber Zap](https://github.com/uber-go/zap)，封装在 `3rd/log`。优化说明和压测结果见 [3rd/log/OPTIMIZATION.md](3rd/log/OPTIMIZATION.md)。

`NewDefaultLogger` 会为包级日志函数打开 caller，并跳过封装层。业务代码直接打日志即可，不必再传 `WithCallerSkip`。未指定 XML 配置路径时，日志模块使用代码中的默认值。

```go
logger, err := log.NewDefaultLogger(
    log.WithConfigPath("3rd/log/config.xml"),
)
if err != nil {
    panic(err)
}
defer logger.Sync()

log.InfoF("node %s listen %s", nodeID, addr)
```

| 参数 | 说明 |
|------|------|
| `WithCaller(true)` | 开启调用位置。`NewDefaultLogger` 已经为包级函数打开 |
| `WithCallerFunc(true)` | 同时打印函数名，如 `main.go:42 Foo()` |
| `WithCallerSkip(n)` | 再包一层时才需要调整。包级函数使用的跳过层数是 3 |
| `WithJSONFile(true)` | 额外写一份 JSON 文件，供 `InfoKV` / `DebugKV` 使用 |
| `WithLevel` | 初始级别。运行中用 `log.SetLevel` 修改 |
| `WithConfigPath(path)` | 显式加载 XML 配置。XML 中存在的值优先于传入的 Option |

`config.xml` 的路径按进程当前工作目录解析。没有传 `WithConfigPath` 时不会自动查找或加载配置文件。配置文件读取或解析失败时 logger 初始化会返回错误。

`jsonFile` 控制是否创建额外的 JSON logger。启用后，`InfoKV` / `DebugKV` 等结构化日志会写入 JSON 文件；普通的 `InfoF` / `WarnF` 等格式化日志仍写入 text 文件。XML 中不配置全局 `suffix`，默认 logger 会为 text 和 JSON sink 分别使用 `.log` 与 `.json`。

控制台输出开启且标准输出连接到终端时，控制台会使用彩色 text 格式；文件仍按各自 sink 的编码格式写入。通过 `go test -v` 查看日志时，测试运行器通常会捕获标准输出，因此不会显示颜色。

---

## 设计目标

1. **Actor 模型**：业务逻辑封装为 Actor，消息驱动、串行处理
2. **分布式路由**：通过 etcd 地址簿和 gRPC 实现跨节点 Call/Send
3. **节点选址**：支持按负载查询 Service 候选节点，Virtual Actor 可配置独立的寻址策略
4. **可观测性**：集成 Jaeger 链路追踪
5. **同玩家串行、多玩家并行**：单个 Actor 消息队列保证串行；不同 Actor 并行

---

## 测试说明

| 测试文件 | 验证内容 |
|----------|----------|
| `call_test.go` | 同步 Call、链式调用、TCC |
| `send_test.go` | Send 异步语义（不阻塞调用方） |
| `core/addressbook/addressbook_test.go` | 节点租约、索引一致性、注册上限、权重和集群隔离 |
| `tests/addressbook_test.go` | 跨节点 Call/Send、低负载查询与显式注册、启动失败回滚和退出清理 |
| `tests/resolver_test.go` | 哈希寻址、远端实例缺失、节点变更、策略隔离、注销期间同 ID 注册 |
| `pubsub_test.go` | 发布订阅 |
| `timer_test.go` | Actor 定时器 |
| `reenter_test.go` | 重入异步调用 |

etcd 服务发现模块使用独立的 `ServiceDiscovery` 实例管理客户端和租约。设计、API 和无 Docker 测试说明见 [3rd/etcd/README.md](3rd/etcd/README.md)。运行 `go test ./3rd/etcd` 会启动进程内的 embedded etcd，不需要外部服务。

---

## 注意事项

- 优先使用 `node.NewProcess` 处理配置、etcd 注册和端口监听错误。`BuildProcessWithOption` 保留旧签名，启动失败会 panic。请在创建节点时传入配置。
- 同一进程可持有多个独立节点。请使用创建时返回的实例，`node.Get()` 只指向最近成功创建的节点。对外服务的节点需使用可达且互不冲突的监听地址。
- `Send` 只保证消息投递成功，不等待 handler 执行完成；测试清理（`Exit`）与业务处理是独立的两个阶段。
- 框架仍在开发中，API 与行为可能变更。

---

## License

待定
