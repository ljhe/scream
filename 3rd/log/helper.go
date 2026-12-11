package log

import (
	"fmt"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const (
	logTypText = iota
	logTypJson
)

//go:noinline
func DebugF(format string, v ...interface{}) {
	printf(logTypText, zapcore.DebugLevel, format, v...)
}

//go:noinline
func DebugKV(msg string, v ...zap.Field) {
	writeKV(logTypJson, zapcore.DebugLevel, msg, v...)
}

//go:noinline
func InfoF(format string, v ...interface{}) {
	printf(logTypText, zapcore.InfoLevel, format, v...)
}

// InfoSprintf is a deprecated alias of InfoF.
//
//go:noinline
func InfoSprintf(format string, v ...interface{}) {
	printf(logTypText, zapcore.InfoLevel, format, v...)
}

//go:noinline
func InfoKV(msg string, v ...zap.Field) {
	writeKV(logTypJson, zapcore.InfoLevel, msg, v...)
}

//go:noinline
func WarnF(format string, v ...interface{}) {
	printf(logTypText, zapcore.WarnLevel, format, v...)
}

//go:noinline
func ErrorF(format string, v ...interface{}) {
	printf(logTypText, zapcore.ErrorLevel, format, v...)
}

//go:noinline
func PanicF(format string, v ...interface{}) {
	printf(logTypText, zapcore.PanicLevel, format, v...)
}

// printf formats the message only when the record will be emitted.
// Panic and above always run, matching zap, because they terminate the goroutine or process.
func printf(typ int, level zapcore.Level, format string, args ...interface{}) {
	logger := activeLogger(typ, level)
	if logger == nil {
		return
	}
	write(logger, level, fmt.Sprintf(format, args...))
}

func writeKV(typ int, level zapcore.Level, msg string, fields ...zap.Field) {
	logger := activeLogger(typ, level)
	if logger == nil {
		return
	}
	write(logger, level, msg, fields...)
}

func activeLogger(typ int, level zapcore.Level) *zap.Logger {
	dl := current.Load()
	if !shouldEmit(dl, level) {
		return nil
	}
	if typ == logTypJson && dl.Json != nil {
		return dl.Json
	}
	return dl.Text
}

func shouldEmit(dl *DefaultLogger, level zapcore.Level) bool {
	if dl == nil || dl.Text == nil {
		return false
	}
	if level >= zapcore.DPanicLevel {
		return true
	}
	return dl.Level.Enabled(level)
}

func write(logger *zap.Logger, level zapcore.Level, msg string, fields ...zap.Field) {
	if ce := logger.Check(level, msg); ce != nil {
		ce.Write(fields...)
	}
}
