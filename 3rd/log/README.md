# 日志模块

`3rd/log` 基于 [Zap](https://github.com/uber-go/zap) 和 `file-rotatelogs`，提供进程级日志、结构化字段、按大小和时间轮转、压缩以及可选的 JSON 日志文件。

## 初始化

通常在程序启动时创建进程级 logger，并在程序退出前调用 `Sync` 刷出缓冲并关闭日志文件：

```go
logger, err := log.NewDefaultLogger()
if err != nil {
    panic(err)
}
defer logger.Sync()

log.InfoF("service started")
```

`NewDefaultLogger` 会安装包级日志函数使用的 logger。创建失败时会返回错误，并保留此前的 logger。初始化前的包级日志会写到标准错误输出。

## XML 配置

配置文件不会自动查找。使用 `WithConfigPath` 显式指定路径：

```go
logger, err := log.NewDefaultLogger(
    log.WithConfigPath("3rd/log/config.xml"),
)
if err != nil {
    panic(err)
}
defer logger.Sync()
```

配置路径按进程当前工作目录解析。Go Option 先应用，随后读取 XML；XML 中配置的参数会覆盖对应 Option。未指定配置路径时使用代码中的默认值和传入的 Option。配置文件无法读取或解析时，初始化返回错误。

项目提供的示例配置在 [config.xml](config.xml)。当前示例启用了 debug 级别、caller、标准输出和额外 JSON 文件，并将日志保留 30 天。可以按部署需要修改。常用字段如下：

| XML 字段 | 用途 |
|---|---|
| `level` | 最低日志级别，如 `debug`、`info`、`warn`、`error` |
| `caller` | 是否记录调用文件和行号 |
| `callerFunc` | caller 信息中是否包含短函数名 |
| `callerSkip` | 记录 caller 时额外跳过的调用栈层数 |
| `outStd` | 是否同时输出到标准输出 |
| `jsonFile` | 是否创建额外 JSON 日志文件 |
| `globPattern` | 日志文件名和 strftime 时间格式 |
| `maxSize` | 单文件大小上限，单位 MiB |
| `maxAge` | 按天保留日志 |
| `maxBackups` | 按文件数量保留日志 |
| `rotationSize` | 轮转大小，单位字节 |
| `rotationTime` | 轮转间隔，使用 Go duration 格式，如 `1h` |
| `logMaxAge` | 轮转文件保留时长，使用 Go duration 格式 |
| `rotationCount` | 轮转文件保留数量 |
| `compress` | 是否 gzip 压缩轮转后的文件 |
| `linkName` | 当前活动日志文件的可选符号链接 |

XML 中没有全局 `suffix` 字段。默认 logger 会自行创建 `.log` text sink；仅当 `jsonFile` 为 `true` 时再创建 `.json` sink。按年龄和按数量的保留方式应择一配置。`maxSize` 和 `rotationSize` 同时设置时，两者换算出的大小必须一致。

## 日志函数

### 格式化日志

`InfoF`、`DebugF`、`WarnF`、`ErrorF` 和 `PanicF` 使用 `fmt.Sprintf` 格式：

```go
log.InfoF("node %s started on port %d", nodeID, port)
log.ErrorF("load config failed: %v", err)
```

格式占位符应与参数匹配。多余或不足的参数不会自动丢弃：`go test` 的 vet 检查可能报告格式错误，运行时格式化结果也会包含错误标记。

### 结构化日志

`InfoKV` 和 `DebugKV` 接收 Zap 字段，适合输出结构体和键值数据：

```go
type NodeInfo struct {
    ID   string
    Port uint16
}

info := NodeInfo{ID: "node-1", Port: 8080}
log.InfoKV("node registered", zap.Any("node", info))
```

启用 `jsonFile` 后，结构化日志会写入额外的 JSON 文件。未启用时，字段附加到 text 日志。普通的 `InfoF` 等格式化日志写入 text sink，不会因为启用了 `jsonFile` 就复制到 JSON 文件。

## 输出和颜色

- `outStd=true` 时，日志会写入标准输出和对应文件；`false` 时只写文件。
- 标准输出被识别为终端时，控制台使用彩色 text 格式，日志文件仍按自己的编码格式写入。
- `go test -v` 通常会捕获标准输出，因此测试日志一般不会显示终端颜色。
- `NewDefaultLogger` 始终创建 text 文件；JSON 文件由 `jsonFile` 控制。

## 运行时调整级别

`SetLevel` 可以修改当前进程 logger 的级别，text 和 JSON logger 共用同一个级别：

```go
log.SetLevel(zapcore.DebugLevel)
```

可用级别包括 `DebugLevel`、`InfoLevel`、`WarnLevel`、`ErrorLevel`、`DPanicLevel`、`PanicLevel` 和 `FatalLevel`。

## 文件轮转和清理

默认文件名格式为 `./logs/scream.log.%Y%m%d%H`，没有时间格式标记的 pattern 会自动补上小时标记。默认单文件大小约为 1 GiB，轮转周期为 1 小时，默认保留 7 天。`WithMaxSize` 的单位是 MiB，`WithRotationSize` 的单位是字节。

按时间保留和按数量保留不能同时生效。可以使用 `WithMaxAge` / `logMaxAge` 设置保留时长，或使用 `WithMaxBackups` / `WithRotationCount` 设置保留数量。`WithCompress(true)` 会在文件轮转后压缩旧日志。默认不创建符号链接。

## 测试

运行日志模块测试：

```text
go test ./3rd/log
```

优化背景和压测数据见 [OPTIMIZATION.md](OPTIMIZATION.md)。
