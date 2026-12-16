package logger

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cooperspencer/gickup/types"
	"github.com/rs/zerolog"
)

func TestNewRollingFileCreatesDirectory(t *testing.T) {
	t.Parallel()

	logDir := filepath.Join(t.TempDir(), "logs")

	writer := NewRollingFile(types.FileLogging{Dir: logDir, File: "gickup.log", MaxAge: 7})
	if writer == nil {
		t.Fatal("expected rolling file writer")
	}

	if info, err := os.Stat(logDir); err != nil || !info.IsDir() {
		t.Fatalf("expected log dir to exist, err=%v", err)
	}
}

//nolint:paralleltest // Mutates package-global exitcode and must remain serial.
func TestErrorHookSetsExitCode(t *testing.T) {
	exitcode = 0
	hook := ErrorHook{}

	hook.Run(nil, zerolog.InfoLevel, "info")
	if got := GetExitCode(); got != 0 {
		t.Fatalf("GetExitCode() after info = %d, want 0", got)
	}

	hook.Run(nil, zerolog.ErrorLevel, "error")
	if got := GetExitCode(); got != 1 {
		t.Fatalf("GetExitCode() after error = %d, want 1", got)
	}

	ResetExitCode()
	if got := GetExitCode(); got != 0 {
		t.Fatalf("GetExitCode() after reset = %d, want 0", got)
	}
}

//nolint:paralleltest // Mutates package-global exitcode and must remain serial.
func TestWarnDoesNotSetExitCode(t *testing.T) {
	ResetExitCode()
	hook := ErrorHook{}

	hook.Run(nil, zerolog.WarnLevel, "warn")
	if got := GetExitCode(); got != 0 {
		t.Fatalf("GetExitCode() after warn = %d, want 0", got)
	}
}

func TestCreateLoggerHandlesFailedRollingFile(t *testing.T) {
	t.Parallel()

	blockingFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blockingFile, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocking file: %v", err)
	}

	l := CreateLogger(types.Logging{
		FileLogging: types.FileLogging{
			Dir:  filepath.Join(blockingFile, "subdir"),
			File: "gickup.log",
		},
	})
	// Must not panic even though NewRollingFile returned nil.
	l.Info().Msg("hello")
}

//nolint:paralleltest // Mutates package-global exitcode and errorCount.
func TestSilentLoggerStillFiresErrorHookAndTracksErrorCount(t *testing.T) {
	ResetExitCode()

	l := CreateLoggerWithOptions(types.Logging{}, zerolog.InfoLevel, true)
	l.Info().Msg("ignored on stderr")
	if got := GetErrorCount(); got != 0 {
		t.Fatalf("GetErrorCount() after info = %d, want 0", got)
	}

	l.Error().Msg("boom")
	if got := GetExitCode(); got != 1 {
		t.Fatalf("GetExitCode() after silent error = %d, want 1", got)
	}
	if got := GetErrorCount(); got != 1 {
		t.Fatalf("GetErrorCount() after 1st error = %d, want 1", got)
	}

	l.Error().Msg("boom 2")
	if got := GetErrorCount(); got != 2 {
		t.Fatalf("GetErrorCount() after 2nd error = %d, want 2", got)
	}
}
