package log

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func TestDebugSkipsFormatWhenDisabled(t *testing.T) {
	dir, _ := newTestLogger(t)
	DebugF("boom %s", badStringer{})

	body := syncedBody(t, dir)
	if strings.Contains(body, "boom") {
		t.Fatalf("disabled debug was written: %s", body)
	}
}

func TestCallerIsCallSite(t *testing.T) {
	dir, _ := newTestLogger(t)
	InfoF("caller-marker")

	body := syncedBody(t, dir)
	if !strings.Contains(body, "caller-marker") {
		t.Fatalf("missing message: %s", body)
	}
	if !strings.Contains(body, "zap_test.go:") {
		t.Fatalf("caller should be the test file: %s", body)
	}
	if strings.Contains(body, "helper.go:") {
		t.Fatalf("caller landed on the helper: %s", body)
	}
}

func TestWarnIsOneLineWithoutANSI(t *testing.T) {
	dir, _ := newTestLogger(t)
	WarnF("warn-marker")

	body := syncedBody(t, dir)
	if strings.Count(body, "warn-marker") != 1 {
		t.Fatalf("warn count=%d body=%s", strings.Count(body, "warn-marker"), body)
	}
	if strings.Contains(body, "[WARN]") || strings.Contains(body, "\033") {
		t.Fatalf("duplicate console decoration leaked into the file: %s", body)
	}
}

func TestErrorStackComesFromZap(t *testing.T) {
	dir, _ := newTestLogger(t)
	ErrorF("error-marker")

	body := syncedBody(t, dir)
	if !strings.Contains(body, "error-marker") {
		t.Fatalf("missing message: %s", body)
	}
	if !strings.Contains(body, "TestErrorStackComesFromZap") {
		t.Fatalf("stack should include the test function: %s", body)
	}
	if strings.Contains(body, "Stack Trace:") || strings.Contains(body, "[ERROR]") || strings.Contains(body, "helper.go:") {
		t.Fatalf("old manual stack leaked into the file: %s", body)
	}
}

func TestKVUsesTextLoggerUntilJSONEnabled(t *testing.T) {
	dir, _ := newTestLogger(t)
	InfoKV("kv-marker", zap.String("color", "red"))

	body := syncedBody(t, dir)
	if !strings.Contains(body, "kv-marker") || !strings.Contains(body, "red") {
		t.Fatalf("kv fields missing: %s", body)
	}
	if strings.Contains(joinedNames(t, dir), ".json.") {
		t.Fatalf("json file created without WithJSONFile: %s", joinedNames(t, dir))
	}
}

func TestJSONFileReceivesKV(t *testing.T) {
	dir, _ := newTestLogger(t, WithJSONFile(true))
	InfoF("text-marker")
	InfoKV("json-marker", zap.String("color", "blue"))

	_ = current.Load().Sync()
	names := joinedNames(t, dir)
	if !strings.Contains(names, ".log.") || !strings.Contains(names, ".json.") {
		t.Fatalf("expected text and json files, got %s", names)
	}

	var textBody, jsonBody string
	walkLogs(t, dir, func(name, body string) {
		if strings.Contains(name, ".json.") {
			jsonBody += body
			return
		}
		textBody += body
	})
	if !strings.Contains(textBody, "text-marker") {
		t.Fatalf("text file missing text record: %s", textBody)
	}
	if strings.Contains(textBody, "json-marker") {
		t.Fatalf("text file received the kv record: %s", textBody)
	}
	if !strings.Contains(jsonBody, "json-marker") || !strings.Contains(jsonBody, "blue") {
		t.Fatalf("json file missing kv record: %s", jsonBody)
	}
}

func TestSetLevelFiltersInfo(t *testing.T) {
	dir, logger := newTestLogger(t)
	logger.SetLevel(zapcore.ErrorLevel)
	WarnF("hidden %s", badStringer{})
	ErrorF("shown-error")

	body := syncedBody(t, dir)
	if strings.Contains(body, "hidden") {
		t.Fatalf("warn was written above the level: %s", body)
	}
	if !strings.Contains(body, "shown-error") {
		t.Fatalf("error was dropped: %s", body)
	}
}

func TestInvalidOptionsDoNotReplaceLogger(t *testing.T) {
	prev := current.Load()
	_, err := NewDefaultLogger(WithMaxAge(time.Hour), WithRotationCount(2))
	if err == nil {
		t.Fatal("expected retention conflict")
	}
	if current.Load() != prev {
		t.Fatal("failed init replaced the process logger")
	}
}

func TestMaxSizeMapsOntoRotationSize(t *testing.T) {
	opt, err := NewOptions(WithMaxSize(10))
	if err != nil {
		t.Fatal(err)
	}
	if opt.RotationSize != 10*1024*1024 {
		t.Fatalf("rotation size = %d", opt.RotationSize)
	}

	opt, err = NewOptions(func(o *Options) error {
		o.MaxSize = 8
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if opt.RotationSize != 8*1024*1024 {
		t.Fatalf("direct MaxSize did not apply, rotation size = %d", opt.RotationSize)
	}
}

func TestRotationSizeAloneStays(t *testing.T) {
	const want = 50 * 1024 * 1024
	opt, err := NewOptions(WithRotationSize(want))
	if err != nil {
		t.Fatal(err)
	}
	if opt.RotationSize != want {
		t.Fatalf("rotation size = %d", opt.RotationSize)
	}
}

func TestSizeFieldsMustAgree(t *testing.T) {
	_, err := NewOptions(func(o *Options) error {
		o.MaxSize = 10
		o.RotationSize = 20
		return nil
	})
	if err == nil {
		t.Fatal("expected disagreeing size fields to fail")
	}
}

func TestDefaultRetentionIsSevenDays(t *testing.T) {
	opt, err := NewOptions()
	if err != nil {
		t.Fatal(err)
	}
	if opt.LogMaxAge != time.Duration(DefaultMaxAge)*24*time.Hour {
		t.Fatalf("age = %s", opt.LogMaxAge)
	}
	if opt.RotationCount != 0 {
		t.Fatalf("count = %d", opt.RotationCount)
	}
}

func TestMaxBackupsSwitchesToCountMode(t *testing.T) {
	opt, err := NewOptions(WithMaxBackups(5))
	if err != nil {
		t.Fatal(err)
	}
	if opt.RotationCount != 5 {
		t.Fatalf("count = %d", opt.RotationCount)
	}
	if opt.LogMaxAge != 0 {
		t.Fatalf("age = %s, want count mode", opt.LogMaxAge)
	}
}

func TestDirectMaxAgeDays(t *testing.T) {
	opt, err := NewOptions(func(o *Options) error {
		o.MaxAge = 3
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if opt.LogMaxAge != 3*24*time.Hour {
		t.Fatalf("age = %s", opt.LogMaxAge)
	}
}

func TestFilenamePatternPlacesSuffixBeforeTime(t *testing.T) {
	got := filenamePattern("./logs/scream.%Y%m%d%H", SuffixText)
	want := "./logs/scream.log.%Y%m%d%H"
	if got != want {
		t.Fatalf("got %s", got)
	}

	got = filenamePattern("utils_2026-12-11", SuffixJson)
	want = "utils_2026-12-11.json.%Y%m%d%H"
	if got != want {
		t.Fatalf("got %s", got)
	}
}

func TestRotatedFileNameContainsHour(t *testing.T) {
	dir := t.TempDir()
	logger, err := NewDefaultLogger(
		WithGlobPattern(filepath.Join(dir, "plain")),
		WithOutStd(false),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logger.Sync() })
	InfoF("rotate-marker")
	if err := logger.Sync(); err != nil {
		t.Fatal(err)
	}

	names := joinedNames(t, dir)
	if !regexp.MustCompile(`plain\.log\.\d{10}`).MatchString(names) {
		t.Fatalf("hourly file name missing: %s", names)
	}
}

func TestGzipFileReplacesSource(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "old.log")
	if err := os.WriteFile(path, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := gzipFile(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("source still exists: %v", err)
	}
	if _, err := os.Stat(path + ".gz"); err != nil {
		t.Fatal(err)
	}
}

func TestPanicFPanics(t *testing.T) {
	_, _ = newTestLogger(t)
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic")
		}
	}()
	PanicF("panic-marker")
}

func TestBeforeInitDoesNotPanic(t *testing.T) {
	prev := current.Load()
	t.Cleanup(func() { current.Store(prev) })
	level := zap.NewAtomicLevelAt(zapcore.InfoLevel)
	core := zapcore.NewCore(
		zapcore.NewConsoleEncoder(zap.NewDevelopmentEncoderConfig()),
		zapcore.AddSync(io.Discard),
		level,
	)
	current.Store(&DefaultLogger{Text: zap.New(core), Level: level})
	InfoF("startup %s", "ok")
	DebugF("skip %s", badStringer{})
}

func BenchmarkWrite(b *testing.B) {
	dir := b.TempDir()
	_, err := NewDefaultLogger(
		WithGlobPattern(filepath.Join(dir, "bench.%Y%m%d%H")),
		WithOutStd(false),
	)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = current.Load().Sync() })

	str := strings.Repeat("a", 214)
	b.Run("InfoF", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			InfoF("this is test. str:%s", str)
		}
	})
	b.Run("InfoKV", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			InfoKV("this is test.", zap.String("str", str))
		}
	})
	b.Run("DebugFDisabled", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			DebugF("this is test. str:%s", str)
		}
	})
	b.Run("InfoFParallel", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				InfoF("this is test. str:%s", str)
			}
		})
	})
}

type badStringer struct{}

func (badStringer) String() string {
	panic("formatted")
}

func newTestLogger(t *testing.T, opts ...Option) (string, *DefaultLogger) {
	t.Helper()
	dir := t.TempDir()
	all := make([]Option, 0, len(opts)+2)
	all = append(all, opts...)
	all = append(all,
		WithGlobPattern(filepath.Join(dir, "app.%Y%m%d%H")),
		WithOutStd(false),
	)
	logger, err := NewDefaultLogger(all...)
	if err != nil {
		t.Fatalf("new logger: %v", err)
	}
	t.Cleanup(func() { _ = logger.Sync() })
	return dir, logger
}

func syncedBody(t *testing.T, dir string) string {
	t.Helper()
	if err := current.Load().Sync(); err != nil {
		t.Fatalf("sync: %v", err)
	}
	var b strings.Builder
	walkLogs(t, dir, func(name, body string) {
		if strings.HasSuffix(name, "_lock") || strings.HasSuffix(name, "_symlink") {
			return
		}
		b.WriteString(body)
	})
	return b.String()
}

func joinedNames(t *testing.T, dir string) string {
	t.Helper()
	var names []string
	walkLogs(t, dir, func(name, _ string) {
		names = append(names, name)
	})
	return strings.Join(names, ",")
}

func walkLogs(t *testing.T, dir string, fn func(name, body string)) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		fn(entry.Name(), string(data))
	}
}
