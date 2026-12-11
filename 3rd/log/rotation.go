package log

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	rotatelogs "github.com/lestrrat-go/file-rotatelogs"
)

// NewRotation builds a size-and-time rotated file.
// Patterns without a strftime token get ".%Y%m%d%H" so hourly rotation and cleanup have distinct names.
// The suffix is inserted before the time token. A trailing ".1" from size rotation then still matches the purge glob.
func NewRotation(options *Options) (io.WriteCloser, error) {
	if options == nil {
		return nil, fmt.Errorf("log: options is nil")
	}

	pattern := filenamePattern(options.GlobPattern, options.Suffix)
	rotateOpts := []rotatelogs.Option{
		rotatelogs.WithRotationSize(options.RotationSize),
		rotatelogs.WithRotationTime(options.RotationTime),
		rotatelogs.WithMaxAge(options.LogMaxAge),
		rotatelogs.WithRotationCount(options.RotationCount),
	}
	if options.LinkName != "" {
		rotateOpts = append(rotateOpts, rotatelogs.WithLinkName(options.LinkName))
	}
	if options.Compress {
		rotateOpts = append(rotateOpts, rotatelogs.WithHandler(rotatelogs.HandlerFunc(gzipRotatedFile)))
	}
	return rotatelogs.New(pattern, rotateOpts...)
}

func filenamePattern(pattern, suffix string) string {
	if pattern == "" {
		pattern = defaultGlobPattern
	}
	if !strings.Contains(pattern, "%") {
		pattern += ".%Y%m%d%H"
	}
	if suffix == "" {
		return pattern
	}

	suffix = strings.TrimPrefix(suffix, ".")
	if i := strings.Index(pattern, "%"); i >= 0 {
		return pattern[:i] + suffix + "." + pattern[i:]
	}
	return pattern + "." + suffix
}

func gzipRotatedFile(event rotatelogs.Event) {
	rotated, ok := event.(*rotatelogs.FileRotatedEvent)
	if !ok {
		return
	}
	prev := rotated.PreviousFile()
	if prev == "" || strings.HasSuffix(prev, ".gz") {
		return
	}
	if err := gzipFile(prev); err != nil {
		fmt.Fprintf(os.Stderr, "log: gzip %s: %v\n", prev, err)
	}
}

func gzipFile(path string) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	out, err := os.Create(path + ".gz")
	if err != nil {
		_ = in.Close()
		return err
	}
	zw := gzip.NewWriter(out)
	_, copyErr := io.Copy(zw, in)
	// Windows cannot remove a file that is still open.
	inErr := in.Close()
	gzErr := zw.Close()
	outErr := out.Close()
	if err := errors.Join(copyErr, inErr, gzErr, outErr); err != nil {
		_ = os.Remove(path + ".gz")
		return err
	}
	return os.Remove(path)
}
