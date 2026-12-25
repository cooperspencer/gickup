package webdav

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cooperspencer/gickup/types"
	davserver "golang.org/x/net/webdav"
)

// fakeNetError is a minimal net.Error for table tests.
type fakeNetError struct{ timeout bool }

func (fakeNetError) Error() string   { return "net error" }
func (e fakeNetError) Timeout() bool { return e.timeout }
func (fakeNetError) Temporary() bool { return false }

func TestShouldRetry(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		resp *http.Response
		err  error
		want bool
	}{
		{"503", &http.Response{StatusCode: http.StatusServiceUnavailable}, nil, true},
		{"429", &http.Response{StatusCode: http.StatusTooManyRequests}, nil, true},
		{"500", &http.Response{StatusCode: http.StatusInternalServerError}, nil, true},
		{"502", &http.Response{StatusCode: http.StatusBadGateway}, nil, true},
		{"504", &http.Response{StatusCode: http.StatusGatewayTimeout}, nil, true},
		{"200", &http.Response{StatusCode: http.StatusOK}, nil, false},
		{"404", &http.Response{StatusCode: http.StatusNotFound}, nil, false},
		{"401", &http.Response{StatusCode: http.StatusUnauthorized}, nil, false},
		{"net timeout", nil, fakeNetError{timeout: true}, true},
		{"eof", nil, io.EOF, true},
		{"unexpected eof", nil, io.ErrUnexpectedEOF, true},
		{"conn reset", nil, syscall.ECONNRESET, true},
		{"conn refused", nil, syscall.ECONNREFUSED, true},
		{"broken pipe", nil, syscall.EPIPE, true},
		{"wrapped eof", nil, fmt.Errorf("wrap: %w", io.EOF), true},
		{"context canceled", nil, context.Canceled, false},
		{"context deadline", nil, context.DeadlineExceeded, false},
		{"plain error", nil, errors.New("boom"), false},
		{"non-timeout net", nil, fakeNetError{timeout: false}, false},
	}
	for _, c := range cases {
		if got := shouldRetry(c.resp, c.err); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

// TestRetryAbortsOnContextCancel verifies the backoff sleep yields to a
// canceled request context instead of blocking for the full retry window.
func TestRetryAbortsOnContextCancel(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(60*time.Millisecond, cancel)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	resp, err := (&retryRoundTripper{base: http.DefaultTransport}).RoundTrip(req)
	elapsed := time.Since(start)
	if resp != nil {
		resp.Body.Close()
	}

	if err == nil {
		t.Fatal("expected error from canceled context")
	}
	if elapsed > 400*time.Millisecond {
		t.Fatalf("retry did not abort on cancel: %v (backoff base is 500ms)", elapsed)
	}
}

func TestRetryDoesNotRetryNonRewindableBody(t *testing.T) {
	t.Parallel()

	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	// io.NopCloser hides the underlying reader so req.GetBody is nil (just like *os.File).
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPut, srv.URL, io.NopCloser(strings.NewReader("payload")))
	if err != nil {
		t.Fatal(err)
	}
	req.GetBody = nil

	resp, err := (&retryRoundTripper{base: http.DefaultTransport}).RoundTrip(req)
	if err != nil {
		t.Fatalf("unexpected transport error: %v", err)
	}
	defer resp.Body.Close()

	if got := attempts.Load(); got != 1 {
		t.Fatalf("attempts = %d, want 1 (must not retry consumed non-rewindable body)", got)
	}
}

//nolint:paralleltest // UploadDirToWebDAV mutates package-level sub logger.
func TestUploadDirToWebDAVHandlesTrailingSlash(t *testing.T) {
	var uploaded []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut || r.Method == "MKCOL" {
			if r.Method == http.MethodPut {
				uploaded = append(uploaded, r.URL.Path)
			}
			w.WriteHeader(http.StatusCreated)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := UploadDirToWebDAV(dir+string(os.PathSeparator), types.WebDAVRepo{Url: srv.URL, Path: "backups"}); err != nil {
		t.Fatalf("UploadDirToWebDAV() error = %v", err)
	}
	if len(uploaded) != 1 || uploaded[0] != "/backups/HEAD" {
		t.Fatalf("uploaded paths = %v, want [/backups/HEAD]", uploaded)
	}
}

//nolint:paralleltest // UploadDirToWebDAV mutates package-level sub logger.
func TestUploadDirToWebDAVAfterBranchPathConflict(t *testing.T) {
	for _, c := range []struct{ name, before, after string }{
		{"directory becomes file", "feature/x", "feature"},
		{"file becomes directory", "fix", "fix/y"},
	} {
		t.Run(c.name, func(t *testing.T) {
			remote := t.TempDir()
			srv := httptest.NewServer(&davserver.Handler{
				FileSystem: davserver.Dir(remote),
				LockSystem: davserver.NewMemLS(),
			})
			defer srv.Close()
			repo := types.WebDAVRepo{Url: srv.URL, Path: "backups"}
			heads := filepath.Join("repo.git", "refs", "heads")

			for _, branch := range []string{c.before, c.after} {
				dir := t.TempDir()
				for _, name := range []string{"main", branch} {
					file := filepath.Join(dir, heads, name)
					if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(file, []byte(name), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				if err := UploadDirToWebDAV(dir, repo); err != nil {
					t.Fatalf("UploadDirToWebDAV() with branch %s: %v", branch, err)
				}
				if err := DeleteObjectsNotInRepo(dir, "repo.git", repo); err != nil {
					t.Fatalf("DeleteObjectsNotInRepo() with branch %s: %v", branch, err)
				}
			}

			for _, name := range []string{"main", c.after} {
				got, err := os.ReadFile(filepath.Join(remote, "backups", heads, name))
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != name {
					t.Errorf("branch %s = %q, want %q", name, got, name)
				}
			}
		})
	}
}
