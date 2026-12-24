package webdav

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/cooperspencer/gickup/logger"
	"github.com/cooperspencer/gickup/types"
	"github.com/rs/zerolog"
	gowebdav "github.com/studio-b12/gowebdav"
)

func newClient(repo types.WebDAVRepo, sub zerolog.Logger) *gowebdav.Client {
	t, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		t = &http.Transport{}
	}
	t = t.Clone()
	t.ResponseHeaderTimeout = 60 * time.Second
	c := gowebdav.NewClient(repo.Url, repo.Username, repo.Password)
	c.SetTransport(&retryRoundTripper{base: t, sub: sub})
	return c
}

// UploadDirToWebDAV uploads the contents of a directory to a WebDAV server
func UploadDirToWebDAV(directory string, repo types.WebDAVRepo) error {
	sub := logger.CreateSubLogger("stage", "webdav", "url", repo.Url)
	c := newClient(repo, sub)

	return filepath.Walk(directory, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		relPath, err := filepath.Rel(directory, p)
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(relPath)
		err = uploadFile(c, p, path.Join(repo.Path, rel), info.Size())
		if err == nil {
			return nil
		}
		removed, conflictErr := removeConflict(c, repo.Path, rel)
		if conflictErr != nil || !removed {
			return err
		}
		sub.Debug().Msgf("Removed an old entry in the way of %s from webdav", rel)
		return uploadFile(c, p, path.Join(repo.Path, rel), info.Size())
	})
}

func uploadFile(c *gowebdav.Client, local, remote string, size int64) error {
	f, err := os.Open(local)
	if err != nil {
		return err
	}
	defer f.Close()
	return c.WriteStreamWithLength(remote, f, size, 0o644)
}

// removeConflict deletes a remote entry that blocks the upload of rel and
// reports whether there was one. Replacing branch "a/b" with "a" leaves a
// directory where the file belongs, replacing "a" with "a/b" leaves a file
// where the directory belongs.
func removeConflict(c *gowebdav.Client, root, rel string) (bool, error) {
	parts := strings.Split(rel, "/")
	for i := range parts {
		remote := path.Join(root, path.Join(parts[:i+1]...))
		info, err := c.Stat(remote)
		if err != nil {
			return false, err
		}
		if isFile := i == len(parts)-1; info.IsDir() == isFile {
			return true, c.RemoveAll(remote)
		}
	}
	return false, nil
}

// DeleteObjectsNotInRepo deletes files from the WebDAV server that are not present in the repository
func DeleteObjectsNotInRepo(directory, repoName string, repo types.WebDAVRepo) error {
	sub := logger.CreateSubLogger("stage", "webdav", "url", repo.Url)
	c := newClient(repo, sub)
	root := path.Join(repo.Path, repoName)

	keys, err := walkRemote(c, root)
	if err != nil {
		// Nothing uploaded yet.
		if gowebdav.IsErrNotFound(err) {
			return nil
		}
		return err
	}
	for _, key := range keys {
		if _, statErr := os.Stat(filepath.Join(directory, repoName, filepath.FromSlash(key))); statErr == nil {
			continue
		} else if !os.IsNotExist(statErr) {
			return statErr
		}
		sub.Debug().Msgf("Removing %s from webdav", key)
		if err := c.RemoveAll(path.Join(root, key)); err != nil {
			return err
		}
	}

	return nil
}

// walkRemote returns the keys relative to dir of every regular file beneath it.
func walkRemote(c *gowebdav.Client, dir string) ([]string, error) {
	var files []string
	prefix := strings.TrimSuffix(dir, "/") + "/"
	visited := map[string]bool{}

	var walk func(current string) error
	walk = func(current string) error {
		if visited[current] {
			return nil
		}
		visited[current] = true
		entries, err := c.ReadDir(current)
		if err != nil {
			return err
		}
		for _, e := range entries {
			child := path.Join(current, e.Name())
			if e.IsDir() {
				if err := walk(child); err != nil {
					return err
				}
				continue
			}
			files = append(files, strings.TrimPrefix(child, prefix))
		}
		return nil
	}
	if err := walk(dir); err != nil {
		return nil, err
	}
	return files, nil
}

// retryRoundTripper retries transient failures with exponential backoff,
// rewinding seekable bodies via GetBody so PUTs replay the full payload.
type retryRoundTripper struct {
	base http.RoundTripper
	sub  zerolog.Logger
}

func (r *retryRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	const maxAttempts = 3
	backoff := 500 * time.Millisecond

	resp, err := r.base.RoundTrip(req)
	for attempt := 1; canRetryBody(req) && shouldRetry(resp, err) && attempt < maxAttempts; attempt++ {
		// Drain and close the failed response so its connection can be reused.
		if resp != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
			resp.Body.Close()
		}

		// Rewind seekable bodies via GetBody so retried PUTs replay the full payload.
		if req.GetBody != nil {
			body, berr := req.GetBody()
			if berr != nil {
				return nil, fmt.Errorf("retry %s %s: rewind body: %w", req.Method, req.URL.Redacted(), berr)
			}
			req.Body = body
		}

		wait := backoff + time.Duration(rand.Int64N(int64(backoff/2)))
		reason := "unknown"
		switch {
		case err != nil:
			reason = err.Error()
		case resp != nil:
			reason = resp.Status
		}
		r.sub.Warn().Msgf("%s %s: attempt %d failed (%s); retrying in %v",
			req.Method, req.URL.Redacted(), attempt, reason, wait)

		// Back off with jitter, bailing out immediately if the request was cancelled.
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-req.Context().Done():
			timer.Stop()
			return nil, req.Context().Err()
		}
		backoff *= 2

		resp, err = r.base.RoundTrip(req)
	}
	return resp, err
}

func canRetryBody(req *http.Request) bool {
	return req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
}

func shouldRetry(resp *http.Response, err error) bool {
	if err != nil {
		// Context cancellations are intentional, not transient
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return false
		}
		// Only retry transient network failures
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return true
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return true
		}
		if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) ||
			errors.Is(err, syscall.EPIPE) {
			return true
		}
		return false
	}
	switch resp.StatusCode {
	case http.StatusTooManyRequests, // 429
		http.StatusInternalServerError, // 500
		http.StatusBadGateway,          // 502
		http.StatusServiceUnavailable,  // 503
		http.StatusGatewayTimeout:      // 504
		return true
	}
	return false
}
