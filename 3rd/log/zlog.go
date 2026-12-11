package log

import (
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// helperCallerSkip skips the exported helper. The formatting wrappers are inlined into it.
// zap already skips its own check frame. This value is covered by TestCallerIsCallSite.
const helperCallerSkip = 3

// current is the process-wide logger used by the package helpers.
// It is never nil after init.
var current atomic.Pointer[DefaultLogger]

func init() {
	current.Store(newFallbackLogger())
}

// DefaultLogger is the process logger.
// Text is the human-readable logger. Json is set only when WithJSONFile is enabled.
type DefaultLogger struct {
	Text  *zap.Logger
	Json  *zap.Logger
	Level zap.AtomicLevel

	sinks []*logSink
}

type logSink struct {
	once    sync.Once
	err     error
	logger  *zap.Logger
	buffers []*zapcore.BufferedWriteSyncer
	closers []io.Closer
}

func (s *logSink) close() error {
	if s == nil {
		return nil
	}
	s.once.Do(func() {
		var err error
		if s.logger != nil {
			err = s.logger.Sync()
		}
		for _, buffer := range s.buffers {
			if buffer == nil {
				continue
			}
			err = errors.Join(err, buffer.Stop())
		}
		for _, closer := range s.closers {
			if closer == nil {
				continue
			}
			err = errors.Join(err, closer.Close())
		}
		s.err = err
	})
	return s.err
}

// NewDefaultLogger builds the process logger and installs it.
// A failed build leaves the previous logger in place.
// Text output is always created. A JSON file is created only when WithJSONFile(true) is set.
func NewDefaultLogger(opts ...Option) (*DefaultLogger, error) {
	base, err := NewOptions(opts...)
	if err != nil {
		return nil, err
	}

	level := zap.NewAtomicLevelAt(base.Level)
	textSink, err := newSink(level, cloneOpts(opts, WithSuffix(SuffixText), WithCaller(true), WithCallerSkip(helperCallerSkip))...)
	if err != nil {
		return nil, err
	}

	logger := &DefaultLogger{
		Text:  textSink.logger,
		Level: level,
		sinks: []*logSink{textSink},
	}
	if base.JSONFile {
		jsonSink, jsonErr := newSink(level, cloneOpts(opts, WithSuffix(SuffixJson), WithCaller(true), WithCallerSkip(helperCallerSkip))...)
		if jsonErr != nil {
			_ = textSink.close()
			return nil, jsonErr
		}
		logger.Json = jsonSink.logger
		logger.sinks = append(logger.sinks, jsonSink)
	}

	if prev := current.Swap(logger); prev != nil {
		_ = prev.Sync()
	}
	return logger, nil
}

// Sync flushes buffered records and closes rotated files.
// It is safe to call more than once.
func (dl *DefaultLogger) Sync() error {
	if dl == nil {
		return nil
	}
	if len(dl.sinks) == 0 {
		if dl.Text != nil {
			return dl.Text.Sync()
		}
		return nil
	}
	var err error
	for _, sink := range dl.sinks {
		err = errors.Join(err, sink.close())
	}
	return err
}

// SetLevel changes the level of this logger, including the JSON logger when it shares the same level.
func (dl *DefaultLogger) SetLevel(level zapcore.Level) {
	if dl == nil {
		return
	}
	dl.Level.SetLevel(level)
}

// SetLevel changes the process logger level.
func SetLevel(level zapcore.Level) {
	if dl := current.Load(); dl != nil {
		dl.SetLevel(level)
	}
}

func newFallbackLogger() *DefaultLogger {
	level := zap.NewAtomicLevelAt(DefaultLevel)
	encoderCfg := zap.NewDevelopmentEncoderConfig()
	encoderCfg.EncodeTime = zapcore.ISO8601TimeEncoder
	core := zapcore.NewCore(
		zapcore.NewConsoleEncoder(encoderCfg),
		syncWriter{os.Stderr},
		level,
	)
	logger := zap.New(core,
		zap.AddCaller(),
		zap.AddCallerSkip(helperCallerSkip),
		zap.AddStacktrace(zapcore.ErrorLevel),
	)
	return &DefaultLogger{
		Text:  logger,
		Level: level,
	}
}

func cloneOpts(opts []Option, extra ...Option) []Option {
	out := make([]Option, 0, len(opts)+len(extra))
	out = append(out, opts...)
	out = append(out, extra...)
	return out
}

var (
	retainedMu sync.Mutex
	retained   []*logSink
)

// retainSink keeps NewLogger flushes alive for the process lifetime.
// NewDefaultLogger owns its sinks and stops them in Sync.
func retainSink(sink *logSink) {
	if sink == nil {
		return
	}
	retainedMu.Lock()
	retained = append(retained, sink)
	retainedMu.Unlock()
}
