# 3rd/log 优化说明

日志模块基于 uber-go/zap 和 lestrrat-go/file-rotatelogs。这次改动修了初始化、caller 和滚动配置里的错误，并降低了热路径开销。

## 行为变化

- `NewDefaultLogger` 任一 logger 创建失败时，不再安装半成品。失败前的进程 logger 保持原样。
- 进程 logger 在 `init` 之后即可调用。`NewDefaultLogger` 之前的日志写到 stderr，不会因为空指针 panic。
- `InfoF`、`WarnF`、`ErrorF`、`DebugF`、`PanicF` 先判断级别，关闭的级别不再 `fmt.Sprintf`。`Panic` 及以上仍然总是执行。
- 去掉了 Warn/Error 额外的 `fmt.Printf`。控制台不再出现一条没有时间和 caller 的重复行，Warn 也不会把终端颜色留在后面的输出上。标准输出是终端时，只有控制台那一路使用颜色，文件里不写 ANSI。
- 控制台输出与文件编码分开处理。标准输出是终端且启用了 `OutStd` 时，控制台使用彩色 text 编码；日志文件仍按各自 sink 使用 text 或 JSON 编码。`go test -v` 捕获标准输出时通常不会被识别为终端，因此不会显示颜色。
- Error 及以上的栈改为 `zap.AddStacktrace`。栈从业务调用点开始。
- `NewDefaultLogger` 为包级函数打开 caller，并跳过 3 层封装。自定义的 `file:line` 格式在创建 encoder 之前设置，因此会生效。
- 文件写入经过 256KB 缓冲，最长 1 秒刷盘。崩溃时最多丢掉缓冲区里尚未刷出的记录。退出前调用 `Sync`，它会刷盘、停掉后台刷新，并关闭滚动文件。`Sync` 现在返回 `error`，可以多次调用。
- JSON 文件改为显式开启：`WithJSONFile(true)`。未开启时 `InfoKV` / `DebugKV` 把字段写进文本日志，不再额外占一套滚动文件。
- 文本和 JSON logger 共用同一个 `AtomicLevel`。`SetLevel` 或 `DefaultLogger.SetLevel` 可以在运行中改级别。
- 默认文件名从 `./default.log.log` 改为 `./logs/scream.log.%Y%m%d%H`。没有 strftime 占位符的 pattern 会补上 `.%Y%m%d%H`，后缀放在时间前面，例如 `utils_2026-12-11.log.%Y%m%d%H`。按大小切开的 `name.1` 才能被清理规则匹配到。
- `WithMaxSize` 的单位是 MB，会写入 `RotationSize`。`WithMaxBackups` 或 `WithRotationCount` 切换为按个数保留，此时不再叠加按天保留。`WithMaxAge` 是按时间保留。天数和个数不能同时大于 0，rotatelogs 不支持这种组合。两者都没设置时保留 7 天。
- `WithCompress(true)` 会在文件被滚走之后 gzip 旧文件。Windows 上删除源文件前会先关闭句柄。
- 默认不创建 symlink。Windows 上创建 symlink 通常需要额外权限。
- `WithConfigPath` 可选加载 XML 配置。未设置路径时使用代码默认值和传入的 Option；设置路径后，XML 中存在的值覆盖 Option。配置路径按进程当前工作目录解析，文件读取或解析失败会返回错误。XML 不提供全局 suffix，`NewDefaultLogger` 会分别使用 `.log` 和 `.json`。

## 调用方式

```go
logger, err := log.NewDefaultLogger(
    log.WithConfigPath("3rd/log/config.xml"),
    log.WithGlobPattern("./logs/scream.%Y%m%d%H"),
    log.WithLevel(zapcore.InfoLevel),
    log.WithMaxSize(256),          // 256MB 后按大小滚动
)
if err != nil {
    panic(err)
}
defer logger.Sync()

log.InfoF("node %s ready", nodeID)
log.InfoKV("node ready", zap.String("node", nodeID))
log.SetLevel(zapcore.DebugLevel)
```

进程级日志使用 `NewDefaultLogger`，并在退出时调用 `Sync` 刷出缓冲并关闭文件。

显式加载配置文件的测试示例：

```text
go test -v -run '^TestLoadConfigAndPrintLogs$' ./3rd/log
```

该用例会加载 `3rd/log/config.xml`，把日志写到标准输出和配置指定的 `./logs` 目录。使用 `-v` 可以查看测试输出；测试输出被捕获时通常不带终端颜色。

## 压测

环境：Windows amd64，Intel Core Ultra 5 245KF，Go 1.24.4。优化前、后都关闭 stdout，消息体为 214 字节。优化前写的是未缓冲文件。优化后走 256KB / 1 秒缓冲，循环内不调用 `Sync`。

优化前命令：

```text
go test -bench=Benchmark_ZapLog -benchmem -benchtime=1s -count=1 -run=^$ .
```

| 用例 | ns/op | B/op | allocs/op |
| --- | ---: | ---: | ---: |
| InfoF | 167764 | 1158 | 15 |
| InfoF（同实现的第二次） | 142944 | 1159 | 15 |
| InfoKV | 131682 | 633 | 8 |

优化后命令：

```text
go test -bench=BenchmarkWrite -benchmem -benchtime=1s -count=3 -run=^$ ./3rd/log/
```

三次结果的中位数：

| 用例 | ns/op | B/op | allocs/op |
| --- | ---: | ---: | ---: |
| InfoF | 1282 | 619 | 10 |
| InfoKV | 1174 | 426 | 9 |
| DebugFDisabled | 12.56 | 16 | 1 |
| InfoFParallel | 814.4 | 625 | 10 |

`InfoF` 相对优化前较快的那次（142944 ns/op）约为 111 倍，相对较慢的那次（167764 ns/op）约为 131 倍。`InfoKV` 约为 112 倍。KV 现在会带上 caller，所以分配次数从 8 变成 9，字节数仍然下降。

`DebugF` 在 Info 级别下是关闭的。优化前会先 `Sprintf` 再判断级别，这次没有单独留下优化前的数字。优化后是 12.56 ns/op。剩下的 16 字节、1 次分配来自调用点把参数放进 `...interface{}`，函数体内没有再格式化字符串。

并行 `InfoF` 比单协程更快，说明缓冲之后滚动文件的锁不再按每一条日志独占整段写入。

`go mod tidy` 之后，zap 和 file-rotatelogs 改为直接依赖。仓库里没有引用的 logrus、lumberjack、gorilla/websocket 已从 `go.mod` 去掉。其余条目只是把代码里已经 import 的包标成直接依赖。

复现：

```text
go test -count=1 -timeout 90s ./3rd/log/
go test -bench=BenchmarkWrite -benchmem -benchtime=1s -count=3 -run=^$ -timeout 180s ./3rd/log/
```
