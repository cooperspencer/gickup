package webui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cooperspencer/gickup/logger"
)

//nolint:paralleltest // These handlers use Global, which each test temporarily replaces.
func TestRunningTracksOverlappingRuns(t *testing.T) {
	old := Global
	Global = &store{}
	defer func() { Global = old }()
	check := func(want string) {
		t.Helper()
		w := httptest.NewRecorder()
		handleRunning(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/running", nil))
		if strings.TrimSpace(w.Body.String()) != want {
			t.Fatalf("running = %s, want %s", w.Body.String(), want)
		}
	}
	Global.BeginRun()
	Global.BeginRun()
	check(`{"running":true}`)
	Global.EndRun()
	check(`{"running":true}`)
	w := httptest.NewRecorder()
	handleRun(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/run", strings.NewReader(`{"index":-1}`)))
	if w.Code != http.StatusConflict {
		t.Fatalf("got %d, want conflict", w.Code)
	}
	Global.EndRun()
	check(`{"running":false}`)
}

//nolint:paralleltest // These handlers use Global, which each test temporarily replaces.
func TestAPIRunReservationDoesNotClearScheduledRun(t *testing.T) {
	old := Global
	Global = &store{}
	defer func() { Global = old }()
	finished := make(chan struct{})
	Global.SetRunFunc(func(int) {
		// Simulate a scheduled run starting while the API reservation is held.
		Global.BeginRun()
		close(finished)
	})
	w := httptest.NewRecorder()
	handleRun(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/run", strings.NewReader(`{"index":-1}`)))
	if w.Code != http.StatusAccepted {
		t.Fatalf("got %d, want accepted", w.Code)
	}
	<-finished
	// Wait for the API goroutine to release its reservation.
	deadline := time.Now().Add(time.Second)
	for {
		w = httptest.NewRecorder()
		handleRun(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/run", nil))
		if w.Code != http.StatusConflict {
			t.Fatalf("active scheduled run lost: %d", w.Code)
		}
		if atomic.LoadInt32(&Global.running) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("API reservation not released")
		}
		time.Sleep(time.Millisecond)
	}
	Global.EndRun()
}

//nolint:paralleltest // These handlers use Global, which each test temporarily replaces.
func TestConfigCreatesMissingFileAndRejectsInvalidDocuments(t *testing.T) {
	old := Global
	Global = &store{}
	defer func() { Global = old }()
	file := filepath.Join(t.TempDir(), "config", "conf.yml")
	Global.SetConfigFiles([]string{file})
	w := httptest.NewRecorder()
	handleConfig(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/config", nil))
	if w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Fatalf("missing config: %d %s", w.Code, w.Body.String())
	}
	valid := "source:\n  any:\n    - url: /repo\ndestination:\n  local:\n    - path: /backups\n"
	w = httptest.NewRecorder()
	handleConfig(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/config", strings.NewReader(valid)))
	if w.Code != http.StatusOK {
		t.Fatalf("create config: %d %s", w.Code, w.Body.String())
	}
	for _, invalid := range []string{"", "# comment only", "{}", valid + "---\nsource: ["} {
		w = httptest.NewRecorder()
		handleConfig(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/config", strings.NewReader(invalid)))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid config accepted: %q (%d)", invalid, w.Code)
		}
		data, err := os.ReadFile(file)
		if err != nil || string(data) != valid {
			t.Fatalf("existing config changed: %q, %v", data, err)
		}
	}
	w = httptest.NewRecorder()
	handleConfig(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/config", strings.NewReader(valid+"---\n"+valid)))
	if w.Code != http.StatusOK {
		t.Fatalf("multiple valid documents rejected: %s", w.Body.String())
	}
	w = httptest.NewRecorder()
	handleConfig(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/config", strings.NewReader(valid+"cron: invalid cron\n")))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid cron accepted: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	handleConfig(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/config", strings.NewReader(valid+"cron: \"0 22 * * *\"\n")))
	if w.Code != http.StatusOK {
		t.Fatalf("valid cron rejected: %d %s", w.Code, w.Body.String())
	}
}

//nolint:paralleltest // These handlers use Global, which each test temporarily replaces.
func TestConfigWritePreservesPermissionsSymlinkAndSizeLimit(t *testing.T) {
	old := Global
	Global = &store{}
	defer func() { Global = old }()

	dir := t.TempDir()
	realFile := filepath.Join(dir, "real.yml")
	linkFile := filepath.Join(dir, "link.yml")
	initial := "source:\n  any:\n    - url: /repo\n"
	updated := "source:\n  any:\n    - url: /repo2\n"
	if err := os.WriteFile(realFile, []byte(initial), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realFile, linkFile); err != nil {
		t.Fatal(err)
	}

	Global.SetConfigFiles([]string{realFile, linkFile})

	// Regular file update preserves mode and writes atomically.
	w := httptest.NewRecorder()
	handleConfig(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/config?file=0", strings.NewReader(updated)))
	if w.Code != http.StatusOK {
		t.Fatalf("update regular file: %d %s", w.Code, w.Body.String())
	}
	info, err := os.Stat(realFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %o, want 640", info.Mode().Perm())
	}

	// Symlink update preserves symlink and updates target.
	w = httptest.NewRecorder()
	handleConfig(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/config?file=1", strings.NewReader(initial)))
	if w.Code != http.StatusOK {
		t.Fatalf("update symlink file: %d %s", w.Code, w.Body.String())
	}
	linfo, err := os.Lstat(linkFile)
	if err != nil {
		t.Fatal(err)
	}
	if linfo.Mode()&os.ModeSymlink == 0 {
		t.Fatal("symlink was replaced with regular file")
	}
	data, err := os.ReadFile(realFile)
	if err != nil || string(data) != initial {
		t.Fatalf("symlink target = %q, err = %v", data, err)
	}

	// Oversized payload returns 413.
	oversized := strings.Repeat("a", maxConfigBodyBytes+1)
	w = httptest.NewRecorder()
	handleConfig(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/config?file=0", strings.NewReader(oversized)))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized config status = %d, want %d", w.Code, http.StatusRequestEntityTooLarge)
	}
}

//nolint:paralleltest // These handlers use Global, which each test temporarily replaces.
func TestRunValidatesRequestBodyAndIndex(t *testing.T) {
	old := Global
	Global = &store{}
	defer func() { Global = old }()

	called := make(chan int, 2)
	Global.SetConfigs([]ConfigInfo{{Index: 0, Name: "conf.yml"}})
	Global.SetRunFunc(func(idx int) {
		called <- idx
	})

	for _, tc := range []struct {
		name   string
		method string
		body   string
		want   int
	}{
		{name: "wrong method", method: http.MethodGet, want: http.StatusMethodNotAllowed},
		{name: "malformed json", method: http.MethodPost, body: "{bad", want: http.StatusBadRequest},
		{name: "index below -1", method: http.MethodPost, body: `{"index":-2}`, want: http.StatusBadRequest},
		{name: "index out of range", method: http.MethodPost, body: `{"index":1}`, want: http.StatusBadRequest},
	} {
		w := httptest.NewRecorder()
		handleRun(w, httptest.NewRequestWithContext(t.Context(), tc.method, "/api/run", strings.NewReader(tc.body)))
		if w.Code != tc.want {
			t.Fatalf("%s: got %d, want %d", tc.name, w.Code, tc.want)
		}
		if atomic.LoadInt32(&Global.running) != 0 {
			t.Fatalf("%s: leaked running reservation", tc.name)
		}
	}

	w := httptest.NewRecorder()
	handleRun(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/run", strings.NewReader(`{"index":0}`)))
	if w.Code != http.StatusAccepted {
		t.Fatalf("valid index: got %d, want %d", w.Code, http.StatusAccepted)
	}
	if got := <-called; got != 0 {
		t.Fatalf("called with index %d, want 0", got)
	}
	deadline := time.Now().Add(time.Second)
	for atomic.LoadInt32(&Global.running) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("run reservation not released")
		}
		time.Sleep(time.Millisecond)
	}
}

//nolint:paralleltest // These handlers use Global, which each test temporarily replaces.
func TestHandlersEnforceMethodsPathsAndErrorCount(t *testing.T) {
	old := Global
	Global = &store{}
	defer func() { Global = old }()

	w := httptest.NewRecorder()
	handleIndex(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/unknown", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown path: got %d, want 404", w.Code)
	}

	w = httptest.NewRecorder()
	handleIndex(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /: got %d, want 405", w.Code)
	}

	w = httptest.NewRecorder()
	handleLogo(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/logo.png", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /logo.png: got %d, want 405", w.Code)
	}

	w = httptest.NewRecorder()
	handleStatus(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/status", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/status: got %d, want 405", w.Code)
	}

	w = httptest.NewRecorder()
	handleRunning(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/running", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/running: got %d, want 405", w.Code)
	}

	w = httptest.NewRecorder()
	handleConfigs(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/configs", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/configs: got %d, want 405", w.Code)
	}

	// Invalid cron in configs must not increment logger error count.
	beforeErrors := logger.GetErrorCount()
	Global.SetConfigs([]ConfigInfo{{Index: 0, Name: "bad", CronSpec: "not a cron", NextRun: "stale"}})
	w = httptest.NewRecorder()
	handleConfigs(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/configs", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/configs: got %d", w.Code)
	}
	if logger.GetErrorCount() != beforeErrors {
		t.Fatalf("handleConfigs incremented logger error count")
	}
	var got []ConfigInfo
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].NextRun != "" {
		t.Fatalf("unexpected configs response: %+v", got)
	}
}

func TestRecordCapsEntries(t *testing.T) {
	t.Parallel()

	s := &store{}
	for i := range maxEntries + 25 {
		s.Record(BackupEntry{RepoName: "repo", DurationMs: int64(i)})
	}
	if len(s.entries) != maxEntries {
		t.Fatalf("len(entries) = %d, want %d", len(s.entries), maxEntries)
	}
	if s.entries[0].DurationMs != 25 || s.entries[len(s.entries)-1].DurationMs != maxEntries+24 {
		t.Fatalf("unexpected bounds: first=%d last=%d", s.entries[0].DurationMs, s.entries[len(s.entries)-1].DurationMs)
	}
}
