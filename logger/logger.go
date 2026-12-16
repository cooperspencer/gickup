package logger

import (
	"io"
	"os"
	"path"
	"sync/atomic"

	"github.com/cooperspencer/gickup/types"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"gopkg.in/natefinch/lumberjack.v2"
)

var (
	exitcode   int32
	errorCount uint64
)

// NewRollingFile TODO.
func NewRollingFile(config types.FileLogging) io.Writer {
	if config.Dir != "" {
		if err := os.MkdirAll(config.Dir, 0o744); err != nil {
			log.Error().
				Err(err).
				Str("path", config.Dir).
				Msg("can't create log directory")

			return nil
		}
	} else {
		config.Dir = "."
	}

	return &lumberjack.Logger{
		Filename: path.Join(config.Dir, config.File),
		MaxAge:   config.MaxAge, // days
	}
}

// CreateLogger create an instance of Logger.
func CreateLogger(conf types.Logging) zerolog.Logger {
	return CreateLoggerWithOptions(conf, zerolog.GlobalLevel(), false)
}

// CreateLoggerWithOptions creates a Logger with explicit stderr filtering so
// --quiet and --silent only affect stderr while preserving file logging and ErrorHook.
func CreateLoggerWithOptions(conf types.Logging, stderrLevel zerolog.Level, silent bool) zerolog.Logger {
	var writers []io.Writer

	if !silent {
		console := zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: conf.Timeformat}
		writers = append(writers, &zerolog.FilteredLevelWriter{
			Writer: zerolog.LevelWriterAdapter{Writer: console},
			Level:  stderrLevel,
		})
	}

	if conf.FileLogging.File != "" {
		if rf := NewRollingFile(conf.FileLogging); rf != nil {
			writers = append(writers, rf)
		}
	}

	var out io.Writer
	switch len(writers) {
	case 0:
		out = io.Discard
	case 1:
		out = writers[0]
	default:
		out = zerolog.MultiLevelWriter(writers...)
	}

	logger := zerolog.New(out).With().Timestamp().Logger()

	// Attach the error hook to the main logger
	return logger.Hook(&ErrorHook{})
}

// CreateSubLogger create a sublogger for modules
func CreateSubLogger(args ...string) zerolog.Logger {
	sub := log.With()
	for i := 0; i < len(args); i += 2 {
		if i+1 < len(args) {
			key := args[i]
			value := args[i+1]

			// Add key-value pairs to the sublogger
			sub = sub.Str(key, value)
		}
	}

	return sub.Logger()
}

type ErrorHook struct{}

func GetExitCode() int32 {
	return atomic.LoadInt32(&exitcode)
}

// GetErrorCount returns the total number of error-level log events observed.
func GetErrorCount() uint64 {
	return atomic.LoadUint64(&errorCount)
}

// ResetExitCode clears the recorded error state. Only meant for tests.
func ResetExitCode() {
	atomic.StoreInt32(&exitcode, 0)
	atomic.StoreUint64(&errorCount, 0)
}

func (h *ErrorHook) Run(_ *zerolog.Event, level zerolog.Level, _ string) {
	if level == zerolog.ErrorLevel {
		atomic.StoreInt32(&exitcode, 1)
		atomic.AddUint64(&errorCount, 1)
	}
}
