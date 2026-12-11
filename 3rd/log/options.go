package log

import (
	"fmt"
	"io"
	"os"
	"path"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const (
	DefaultMaxSize         = 1024
	DefaultMaxAge          = 7
	DefaultMaxBackups      = 30
	DefaultCompress        = false
	DefaultOutStd          = true
	DefaultTimestampFormat = "2006-01-02 15:04:05.000"
	DefaultLevel           = zapcore.InfoLevel

	// rotatelogs defaults.
	RotateDefaultRotationSize  = 1 * 1024 * 1024 * 1024 // 1 GiB
	RotateDefaultRotationTime  = 1 * time.Hour
	RotateDefaultMaxAge        = 0
	RotateDefaultRotationCount = 0

	SuffixText = ".log"
	SuffixJson = ".json"

	// defaultGlobPattern is rewritten to ./logs/scream.log.%Y%m%d%H before opening the file.
	defaultGlobPattern = "./logs/scream.%Y%m%d%H"
	defaultBufferSize  = 256 * 1024
	// defaultFlushInterval bounds how long a crash can leave records only in memory.
	defaultFlushInterval = time.Second
)

type Options struct {
	Suffix      string                 // file suffix, for example .log or .json
	MaxSize     int                    // max file size in MB, mapped onto RotationSize
	MaxAge      int                    // days to keep files when LogMaxAge is still unset
	MaxBackups  int                    // kept file count, mapped onto RotationCount
	Compress    bool                   // gzip a file after it is rotated away
	OutStd      bool                   // also write to stdout
	JSONFile    bool                   // also create the JSON logger
	EncoderConf *zapcore.EncoderConfig // zap encoder config
	Level       zapcore.Level          // log level
	Caller      bool                   // include caller file and line
	CallerFunc  bool                   // include the short function name in the caller
	CallerSkip  int                    // extra frames to skip for caller info

	// GlobPattern is a rotatelogs filename pattern.
	// A pattern without a strftime token such as %Y receives ".%Y%m%d%H".
	GlobPattern string
	// LinkName is an optional symlink to the active file.
	// Creating it on Windows requires symlink privilege, so the default is empty.
	LinkName string
	// RotationSize is the size in bytes between rotations.
	RotationSize int64
	// RotationTime is the time between rotations.
	RotationTime time.Duration
	// LogMaxAge is how long a rotated file is kept.
	// rotatelogs rejects setting this together with RotationCount.
	LogMaxAge time.Duration
	// RotationCount is how many rotated files are kept.
	RotationCount uint
}

type Option func(*Options) error

func NewOptions(opts ...Option) (*Options, error) {
	opt := &Options{
		Suffix:     "",
		MaxSize:    DefaultMaxSize,
		MaxAge:     DefaultMaxAge,
		MaxBackups: DefaultMaxBackups,
		Compress:   DefaultCompress,
		OutStd:     DefaultOutStd,
		JSONFile:   false,
		EncoderConf: &zapcore.EncoderConfig{
			TimeKey:       "Time",
			LevelKey:      "Level",
			CallerKey:     "Caller",
			MessageKey:    "Msg",
			StacktraceKey: "StackTrace",
			LineEnding:    zapcore.DefaultLineEnding,
			EncodeLevel:   zapcore.CapitalLevelEncoder,
			EncodeTime:    zapcore.ISO8601TimeEncoder, // ISO8601 so Filebeat can parse it
			EncodeCaller:  zapcore.ShortCallerEncoder,
		},
		Level:         DefaultLevel,
		Caller:        false,
		CallerFunc:    false,
		CallerSkip:    0,
		GlobPattern:   defaultGlobPattern,
		LinkName:      "",
		RotationSize:  RotateDefaultRotationSize,
		RotationTime:  RotateDefaultRotationTime,
		LogMaxAge:     RotateDefaultMaxAge,
		RotationCount: RotateDefaultRotationCount,
	}

	for _, o := range opts {
		if err := o(opt); err != nil {
			return nil, err
		}
	}
	if err := opt.resolve(); err != nil {
		return nil, err
	}
	return opt, nil
}

// resolve maps the lumberjack-style fields onto rotatelogs and rejects the combinations rotatelogs cannot honor.
func (o *Options) resolve() error {
	if o.EncoderConf == nil {
		return fmt.Errorf("log: encoder config is nil")
	}
	if err := o.resolveSize(); err != nil {
		return err
	}
	if err := o.resolveRetention(); err != nil {
		return err
	}
	if o.RotationTime <= 0 {
		o.RotationTime = RotateDefaultRotationTime
	}
	return nil
}

func (o *Options) resolveSize() error {
	if o.MaxSize < 0 {
		return fmt.Errorf("log: MaxSize must not be negative")
	}
	if o.RotationSize < 0 {
		return fmt.Errorf("log: RotationSize must not be negative")
	}

	sizeFromMB := int64(o.MaxSize) * 1024 * 1024
	switch {
	case o.MaxSize == DefaultMaxSize && o.RotationSize != RotateDefaultRotationSize:
		return nil
	case o.MaxSize != DefaultMaxSize && o.RotationSize == RotateDefaultRotationSize:
		o.RotationSize = sizeFromMB
		return nil
	case o.MaxSize != DefaultMaxSize && o.RotationSize != RotateDefaultRotationSize && o.RotationSize != sizeFromMB:
		return fmt.Errorf("log: MaxSize (%d MB) and RotationSize (%d bytes) disagree", o.MaxSize, o.RotationSize)
	default:
		if o.RotationSize == RotateDefaultRotationSize {
			o.RotationSize = sizeFromMB
		}
		return nil
	}
}

func (o *Options) resolveRetention() error {
	if o.MaxAge < 0 {
		return fmt.Errorf("log: MaxAge must not be negative")
	}
	if o.MaxBackups < 0 {
		return fmt.Errorf("log: MaxBackups must not be negative")
	}
	if o.LogMaxAge < 0 {
		return fmt.Errorf("log: LogMaxAge must not be negative")
	}
	if o.LogMaxAge == 0 && o.MaxAge > 0 && o.MaxAge != DefaultMaxAge {
		o.LogMaxAge = time.Duration(o.MaxAge) * 24 * time.Hour
	}
	if o.RotationCount == 0 && o.MaxBackups != DefaultMaxBackups && o.MaxBackups > 0 {
		o.RotationCount = uint(o.MaxBackups)
	}
	// rotatelogs returns an error when age and count are both positive.
	if o.LogMaxAge > 0 && o.RotationCount > 0 {
		return fmt.Errorf("log: retention by age and by count cannot both be set")
	}
	if o.LogMaxAge == 0 && o.RotationCount == 0 {
		o.LogMaxAge = time.Duration(DefaultMaxAge) * 24 * time.Hour
	}
	return nil
}

func WithSuffix(s string) Option {
	return func(o *Options) error {
		o.Suffix = s
		return nil
	}
}

func WithMaxSize(s int) Option {
	return func(o *Options) error {
		if s < 0 {
			return fmt.Errorf("log: MaxSize must not be negative")
		}
		o.MaxSize = s
		o.RotationSize = int64(s) * 1024 * 1024
		return nil
	}
}

func WithMaxBackups(b int) Option {
	return func(o *Options) error {
		if b < 0 {
			return fmt.Errorf("log: MaxBackups must not be negative")
		}
		o.MaxBackups = b
		o.RotationCount = uint(b)
		return nil
	}
}

func WithCompress(c bool) Option {
	return func(o *Options) error {
		o.Compress = c
		return nil
	}
}

func WithOutStd(s bool) Option {
	return func(o *Options) error {
		o.OutStd = s
		return nil
	}
}

// WithJSONFile enables a second logger that writes a JSON file.
// Structured KV helpers use that logger when it exists, and otherwise attach fields to the text logger.
func WithJSONFile(enabled bool) Option {
	return func(o *Options) error {
		o.JSONFile = enabled
		return nil
	}
}

func WithEncoderConf(e *zapcore.EncoderConfig) Option {
	return func(o *Options) error {
		o.EncoderConf = e
		return nil
	}
}

func WithLevel(l zapcore.Level) Option {
	return func(o *Options) error {
		o.Level = l
		return nil
	}
}

// WithGlobPattern sets the rotatelogs filename pattern.
func WithGlobPattern(g string) Option {
	return func(o *Options) error {
		o.GlobPattern = g
		return nil
	}
}

func WithLinkName(l string) Option {
	return func(o *Options) error {
		o.LinkName = l
		return nil
	}
}

func WithRotationSize(s int64) Option {
	return func(o *Options) error {
		if s < 0 {
			return fmt.Errorf("log: RotationSize must not be negative")
		}
		o.RotationSize = s
		return nil
	}
}

func WithRotationTime(t time.Duration) Option {
	return func(o *Options) error {
		o.RotationTime = t
		return nil
	}
}

func WithMaxAge(a time.Duration) Option {
	return func(o *Options) error {
		if a < 0 {
			return fmt.Errorf("log: MaxAge must not be negative")
		}
		o.LogMaxAge = a
		return nil
	}
}

func WithRotationCount(c uint) Option {
	return func(o *Options) error {
		o.RotationCount = c
		return nil
	}
}

func WithCaller(c bool) Option {
	return func(o *Options) error {
		o.Caller = c
		return nil
	}
}

func WithCallerFunc(c bool) Option {
	return func(o *Options) error {
		o.CallerFunc = c
		return nil
	}
}

func WithCallerSkip(c int) Option {
	return func(o *Options) error {
		o.CallerSkip = c
		return nil
	}
}

// NewLogger builds one zap logger.
// Prefer NewDefaultLogger for the process-wide helpers.
// The background flush for this logger runs until process exit.
func NewLogger(opts ...Option) (*zap.Logger, error) {
	base, err := NewOptions(opts...)
	if err != nil {
		return nil, err
	}
	sink, err := newSink(zap.NewAtomicLevelAt(base.Level), opts...)
	if err != nil {
		return nil, err
	}
	retainSink(sink)
	return sink.logger, nil
}

func newSink(level zap.AtomicLevel, opts ...Option) (*logSink, error) {
	options, err := NewOptions(opts...)
	if err != nil {
		return nil, err
	}
	applyCallerEncoder(options)

	hook, err := NewRotation(options)
	if err != nil {
		if hook != nil {
			_ = hook.Close()
		}
		return nil, err
	}

	fileBuffer := &zapcore.BufferedWriteSyncer{
		WS:            zapcore.AddSync(hook),
		Size:          defaultBufferSize,
		FlushInterval: defaultFlushInterval,
	}
	sink := &logSink{
		buffers: []*zapcore.BufferedWriteSyncer{fileBuffer},
		closers: []io.Closer{hook},
	}

	fileEncoder := newEncoder(options.Suffix, *options.EncoderConf)
	var core zapcore.Core
	if options.OutStd && options.Suffix == SuffixText && isTerminal(os.Stdout) {
		consoleCfg := *options.EncoderConf
		consoleCfg.EncodeLevel = zapcore.CapitalColorLevelEncoder
		fileCore := zapcore.NewCore(fileEncoder, fileBuffer, level)
		consoleCore := zapcore.NewCore(newEncoder(SuffixText, consoleCfg), syncWriter{os.Stdout}, level)
		core = zapcore.NewTee(fileCore, consoleCore)
	} else if options.OutStd {
		core = zapcore.NewCore(fileEncoder, zapcore.NewMultiWriteSyncer(syncWriter{os.Stdout}, fileBuffer), level)
	} else {
		core = zapcore.NewCore(fileEncoder, fileBuffer, level)
	}

	zapOpts := []zap.Option{zap.AddStacktrace(zapcore.ErrorLevel)}
	if options.Caller {
		zapOpts = append(zapOpts, zap.AddCaller(), zap.AddCallerSkip(options.CallerSkip))
	}
	sink.logger = zap.New(core, zapOpts...)
	return sink, nil
}

func applyCallerEncoder(options *Options) {
	if !options.Caller {
		return
	}
	if options.CallerFunc {
		options.EncoderConf.EncodeCaller = func(caller zapcore.EntryCaller, enc zapcore.PrimitiveArrayEncoder) {
			enc.AppendString(fmt.Sprintf("%s:%d %s()", path.Base(caller.File), caller.Line, funcShortName(caller.Function)))
		}
	} else {
		options.EncoderConf.EncodeCaller = func(caller zapcore.EntryCaller, enc zapcore.PrimitiveArrayEncoder) {
			enc.AppendString(fmt.Sprintf("%s:%d", path.Base(caller.File), caller.Line))
		}
	}
	options.EncoderConf.FunctionKey = zapcore.OmitKey
}

func newEncoder(suffix string, cfg zapcore.EncoderConfig) zapcore.Encoder {
	if suffix == SuffixText {
		return zapcore.NewConsoleEncoder(cfg)
	}
	return zapcore.NewJSONEncoder(cfg)
}

func isTerminal(file *os.File) bool {
	info, err := file.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

// syncWriter ignores Sync. Console handles on Windows return an error from *os.File.Sync.
type syncWriter struct {
	io.Writer
}

func (w syncWriter) Sync() error { return nil }

func funcShortName(name string) string {
	for i := len(name) - 1; i >= 0 && name[i] != '/'; i-- {
		if name[i] == '.' {
			return name[i+1:]
		}
	}
	return name
}
