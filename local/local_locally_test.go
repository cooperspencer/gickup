package local

// These tests change package globals (log.Logger, PATH, exit code), so none of
// them may run in parallel.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cooperspencer/gickup/logger"
	"github.com/cooperspencer/gickup/types"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

const (
	noSpaceMsg = "fatal: write error: No space left on device"
	// Mirror + Structured is how the repos are laid out on disk in production.
	testRepoName = "example.com/owner/repo.git"
)

func requireGit(t *testing.T) string {
	t.Helper()

	if runtime.GOOS == "windows" {
		t.Skip("uses shell scripts")
	}

	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}

	// Keep the user's git config (e.g. commit signing) out of the tests.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")

	return git
}

func runGit(t *testing.T, git, dir string, args ...string) {
	t.Helper()

	cmd := exec.CommandContext(context.Background(), git, args...)
	cmd.Dir = dir

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func initBare(t *testing.T, git, dir string) {
	t.Helper()

	runGit(t, git, "", "init", "--bare", "-q", dir)
	runGit(t, git, "", "-C", dir, "symbolic-ref", "HEAD", "refs/heads/main")
}

// newRemote creates a bare repo and returns its file:// URL and directory.
func newRemote(t *testing.T, git string, withCommit bool) (string, string) {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "remote.git")
	initBare(t, git, dir)

	if withCommit {
		work := t.TempDir()
		runGit(t, git, work, "init", "-q")

		if err := os.WriteFile(filepath.Join(work, "file.txt"), []byte("hello"), 0o644); err != nil {
			t.Fatal(err)
		}

		runGit(t, git, work, "add", ".")
		runGit(t, git, work, "commit", "-q", "-m", "init")
		runGit(t, git, work, "push", "-q", dir, "HEAD:refs/heads/main")
	}

	return "file://" + dir, dir
}

// emptyRemote replaces the remote with a repo that has no refs.
func emptyRemote(t *testing.T, git, dir string) {
	t.Helper()

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}

	initBare(t, git, dir)
}

// fakeGit puts a `git` first on PATH that fails like a full disk for every
// command containing one of failing, no-ops `git lfs` / `git lfs fetch` (so
// git-lfs doesn't have to be installed), and hands everything else to real git.
func fakeGit(t *testing.T, realGit string, failing ...string) {
	t.Helper()

	var script strings.Builder

	script.WriteString("#!/bin/sh\nargs=\" $* \"\n")

	for _, f := range failing {
		fmt.Fprintf(&script, "case \"$args\" in *\" %s \"*) echo %q >&2; exit 128;; esac\n", f, noSpaceMsg)
	}

	script.WriteString("case \"$args\" in \" lfs \"|*\" lfs fetch \"*) exit 0;; esac\n")
	fmt.Fprintf(&script, "exec %q \"$@\"\n", realGit)

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script.String()), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// captureLogs routes the package logger into a buffer with the same ErrorHook
// that production attaches, and resets the exit code.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()

	buf := &bytes.Buffer{}
	oldLogger, oldDelay := log.Logger, retryDelay

	log.Logger = zerolog.New(buf).Hook(&logger.ErrorHook{})
	retryDelay = 0

	logger.ResetExitCode()

	t.Cleanup(func() {
		log.Logger = oldLogger
		retryDelay = oldDelay

		logger.ResetExitCode()
	})

	return buf
}

func logLines(buf *bytes.Buffer, level string) []string {
	var lines []string

	for _, line := range strings.Split(buf.String(), "\n") {
		if strings.Contains(line, fmt.Sprintf(`"level":%q`, level)) {
			lines = append(lines, line)
		}
	}

	return lines
}

func testRepo(url string) types.Repo {
	return types.Repo{Name: "repo", Hoster: "example.com", Owner: "owner", URL: url}
}

func testLocal(t *testing.T, lfs bool) types.Local {
	t.Helper()

	return types.Local{Path: t.TempDir(), Structured: true, Mirror: true, LFS: lfs}
}

// existingMirror simulates a repo that was backed up on an earlier run.
func existingMirror(t *testing.T, git, url string, l types.Local) {
	t.Helper()

	runGit(t, git, "", "clone", "-q", "--mirror", url, filepath.Join(l.Path, testRepoName))
}

func assertFailureLogged(t *testing.T, buf *bytes.Buffer, got bool, wantInError ...string) {
	t.Helper()

	if got {
		t.Error("Locally() = true, want false")
	}

	if code := logger.GetExitCode(); code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}

	for _, line := range logLines(buf, "error") {
		matches := strings.Contains(line, testRepoName)
		for _, want := range wantInError {
			matches = matches && strings.Contains(line, want)
		}

		if matches {
			return
		}
	}

	t.Errorf("no error-level log with %q and %q, logs:\n%s", testRepoName, wantInError, buf)
}

func assertRetriesAreWarnings(t *testing.T, buf *bytes.Buffer) {
	t.Helper()

	retries := 0

	for _, line := range logLines(buf, "warn") {
		if strings.Contains(line, "retry") {
			retries++
		}
	}

	if retries != 4 {
		t.Errorf("retry warnings = %d, want 4, logs:\n%s", retries, buf)
	}

	for _, line := range logLines(buf, "error") {
		if strings.Contains(line, "retry") {
			t.Errorf("retry logged as error: %s", line)
		}
	}
}

//nolint:paralleltest // Mutates globals.
func TestLocallyUpdateFailureIsError(t *testing.T) {
	git := requireGit(t)
	url, _ := newRemote(t, git, true)
	l := testLocal(t, true)
	existingMirror(t, git, url, l)
	fakeGit(t, git, "fetch --all")
	buf := captureLogs(t)

	got := Locally(testRepo(url), l, false)

	assertFailureLogged(t, buf, got, "No space left on device")
	assertRetriesAreWarnings(t, buf)
}

//nolint:paralleltest // Mutates globals.
func TestLocallyCloneFailureIsError(t *testing.T) {
	git := requireGit(t)
	url, _ := newRemote(t, git, true)
	l := testLocal(t, true)
	fakeGit(t, git, "clone")
	buf := captureLogs(t)

	got := Locally(testRepo(url), l, false)

	assertFailureLogged(t, buf, got, "No space left on device")
	assertRetriesAreWarnings(t, buf)
}

//nolint:paralleltest // Mutates globals.
func TestLocallyLFSFetchFailureIsError(t *testing.T) {
	git := requireGit(t)
	url, _ := newRemote(t, git, true)
	l := testLocal(t, true)
	existingMirror(t, git, url, l)
	// the plain fetch succeeds, only the LFS download fails
	fakeGit(t, git, "lfs fetch")
	buf := captureLogs(t)

	got := Locally(testRepo(url), l, false)

	assertFailureLogged(t, buf, got, "No space left on device")
}

//nolint:paralleltest // Mutates globals.
func TestLocallyRepositoryNotFoundIsError(t *testing.T) {
	requireGit(t)

	missing := "file://" + filepath.Join(t.TempDir(), "missing.git")
	buf := captureLogs(t)

	got := Locally(testRepo(missing), testLocal(t, false), false)

	assertFailureLogged(t, buf, got)
}

//nolint:paralleltest // Mutates globals.
func TestLocallyPathIsFileIsError(t *testing.T) {
	git := requireGit(t)
	url, _ := newRemote(t, git, true)
	l := testLocal(t, false)

	target := filepath.Join(l.Path, testRepoName)
	if err := os.MkdirAll(filepath.Dir(target), 0o777); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(target, []byte("not a repo"), 0o644); err != nil {
		t.Fatal(err)
	}

	buf := captureLogs(t)

	got := Locally(testRepo(url), l, false)

	assertFailureLogged(t, buf, got, "is a file")
}

//nolint:paralleltest // Mutates globals.
func TestLocallySuccessIsNotError(t *testing.T) {
	for _, lfs := range []bool{false, true} {
		t.Run(fmt.Sprintf("lfs=%v", lfs), func(t *testing.T) {
			git := requireGit(t)
			url, _ := newRemote(t, git, true)
			l := testLocal(t, lfs)
			fakeGit(t, git)
			buf := captureLogs(t)

			// first run clones, second run finds nothing new
			for run := 1; run <= 2; run++ {
				if !Locally(testRepo(url), l, false) {
					t.Fatalf("run %d: Locally() = false, want true, logs:\n%s", run, buf)
				}
			}

			if code := logger.GetExitCode(); code != 0 {
				t.Errorf("exit code = %d, want 0, logs:\n%s", code, buf)
			}

			if lines := logLines(buf, "error"); len(lines) > 0 {
				t.Errorf("unexpected error logs: %v", lines)
			}
		})
	}
}

// An empty remote is deliberately a warning (upstream #310): a repo that was
// never cloned has nothing to lose.
//
//nolint:paralleltest // Mutates globals.
func TestLocallyEmptyRemoteOnCloneIsWarning(t *testing.T) {
	git := requireGit(t)
	url, _ := newRemote(t, git, false)
	buf := captureLogs(t)

	Locally(testRepo(url), testLocal(t, false), false)

	if code := logger.GetExitCode(); code != 0 {
		t.Errorf("exit code = %d, want 0, logs:\n%s", code, buf)
	}

	warned := false

	for _, line := range logLines(buf, "warn") {
		warned = warned || strings.Contains(line, "remote repository is empty")
	}

	if !warned {
		t.Errorf("no warning about the empty remote, logs:\n%s", buf)
	}
}

// A repo that was backed up before and is empty now was probably wiped
// upstream, which must not pass silently.
//
//nolint:paralleltest // Mutates globals.
func TestLocallyRemoteEmptiedAfterCloneIsError(t *testing.T) {
	for _, lfs := range []bool{false, true} {
		t.Run(fmt.Sprintf("lfs=%v", lfs), func(t *testing.T) {
			git := requireGit(t)
			url, dir := newRemote(t, git, true)
			l := testLocal(t, lfs)
			fakeGit(t, git)
			buf := captureLogs(t)

			if !Locally(testRepo(url), l, false) {
				t.Fatalf("initial backup failed, logs:\n%s", buf)
			}

			emptyRemote(t, git, dir)

			got := Locally(testRepo(url), l, false)

			assertFailureLogged(t, buf, got, "remote repository is empty")
		})
	}
}

// A dry run must leave the destination exactly as it found it.
//
//nolint:paralleltest // Mutates globals.
func TestLocallyDryRunWritesNoZip(t *testing.T) {
	l := testLocal(t, false)
	l.Zip = true

	// The parent is there from an earlier run, so the archive can be created.
	if err := os.MkdirAll(filepath.Dir(filepath.Join(l.Path, testRepoName)), 0o777); err != nil {
		t.Fatal(err)
	}

	buf := captureLogs(t)

	if !Locally(testRepo("https://example.com/owner/repo.git"), l, true) {
		t.Errorf("Locally() = false, want true, logs:\n%s", buf)
	}

	if lines := logLines(buf, "error"); len(lines) > 0 {
		t.Errorf("unexpected error logs: %v", lines)
	}

	if _, err := os.Stat(filepath.Join(l.Path, testRepoName+".zip")); !os.IsNotExist(err) {
		t.Errorf("dry run created %s.zip", testRepoName)
	}
}

//nolint:paralleltest // Mutates globals.
func TestLocallyDryRunKeepsZippedDirectory(t *testing.T) {
	git := requireGit(t)
	url, _ := newRemote(t, git, true)
	l := testLocal(t, false)
	existingMirror(t, git, url, l)

	l.Zip = true
	buf := captureLogs(t)

	if !Locally(testRepo(url), l, true) {
		t.Errorf("Locally() = false, want true, logs:\n%s", buf)
	}

	if _, err := os.Stat(filepath.Join(l.Path, testRepoName, "HEAD")); err != nil {
		t.Errorf("dry run removed the existing backup: %v", err)
	}

	if _, err := os.Stat(filepath.Join(l.Path, testRepoName+".zip")); !os.IsNotExist(err) {
		t.Errorf("dry run created %s.zip", testRepoName)
	}
}

//nolint:paralleltest // Mutates globals.
func TestLocallyDryRunPrunesNothing(t *testing.T) {
	l := testLocal(t, false)
	l.Keep = 1

	old := []string{"1785061240", "1785115104"}
	for _, d := range old {
		if err := os.MkdirAll(filepath.Join(l.Path, testRepoName, d), 0o777); err != nil {
			t.Fatal(err)
		}
	}

	buf := captureLogs(t)

	if !Locally(testRepo("https://example.com/owner/repo.git"), l, true) {
		t.Errorf("Locally() = false, want true, logs:\n%s", buf)
	}

	for _, d := range old {
		if _, err := os.Stat(filepath.Join(l.Path, testRepoName, d)); err != nil {
			t.Errorf("dry run removed backup %s: %v", d, err)
		}
	}
}

//nolint:paralleltest // Mutates globals.
func TestLocallyDryRunWithMissingDestinationDirSucceeds(t *testing.T) {
	l := testLocal(t, false)
	l.Path = filepath.Join(t.TempDir(), "does-not-exist-yet")
	buf := captureLogs(t)

	if !Locally(testRepo("https://example.com/owner/repo.git"), l, true) {
		t.Fatalf("Locally(dry=true) = false for missing destination dir, want true, logs:\n%s", buf)
	}
	if _, err := os.Stat(l.Path); !os.IsNotExist(err) {
		t.Fatalf("dry run should not create destination dir, err=%v", err)
	}
}

//nolint:paralleltest // Mutates globals.
func TestLocallyWritesDescription(t *testing.T) {
	modes := []struct {
		name   string
		bare   bool
		mirror bool
		gitCMD bool
		want   string
	}{
		{name: "regular", want: "repo/.git/description"},
		{name: "bare", bare: true, want: "repo.git/description"},
		{name: "mirror", mirror: true, want: "repo.git/description"},
		{name: "bare mirror", bare: true, mirror: true, want: "repo.git/description"},
		{name: "regular with git", gitCMD: true, want: "repo/.git/description"},
		{name: "mirror with git", mirror: true, gitCMD: true, want: "repo.git/description"},
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			git := requireGit(t)
			url, _ := newRemote(t, git, true)
			l := types.Local{Path: t.TempDir(), Bare: mode.bare, Mirror: mode.mirror, GitCMD: mode.gitCMD}
			buf := captureLogs(t)

			// first run clones, second run updates, an empty description keeps the last one
			for _, step := range []struct{ description, want string }{
				{"first description", "first description\n"},
				{"second description", "second description\n"},
				{"", "second description\n"},
			} {
				repo := testRepo(url)
				repo.Description = step.description

				if !Locally(repo, l, false) {
					t.Fatalf("Locally() = false, want true, logs:\n%s", buf)
				}

				got, err := os.ReadFile(filepath.Join(l.Path, mode.want))
				if err != nil {
					t.Fatal(err)
				}

				if string(got) != step.want {
					t.Errorf("description = %q, want %q", got, step.want)
				}
			}

			if code := logger.GetExitCode(); code != 0 {
				t.Errorf("exit code = %d, want 0, logs:\n%s", code, buf)
			}
		})
	}
}

func runGitOut(t *testing.T, git, dir string, args ...string) string {
	t.Helper()

	cmd := exec.CommandContext(context.Background(), git, args...)
	cmd.Dir = dir

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}

	return strings.TrimSpace(string(out))
}

func newSHA256Remote(t *testing.T, git string, withCommit bool) (string, string, string) {
	t.Helper()

	root := t.TempDir()
	remoteDir := filepath.Join(root, "remote-sha256.git")
	workDir := filepath.Join(root, "work")

	runGit(t, git, "", "init", "--bare", "--object-format=sha256", "-q", remoteDir)
	runGit(t, git, "", "-C", remoteDir, "symbolic-ref", "HEAD", "refs/heads/main")

	if withCommit {
		runGit(t, git, "", "init", "-b", "main", "--object-format=sha256", "-q", workDir)
		if err := os.WriteFile(filepath.Join(workDir, "README.md"), []byte("hello sha256\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, git, workDir, "add", ".")
		runGit(t, git, workDir, "commit", "-q", "-m", "initial sha256")
		runGit(t, git, workDir, "tag", "v1.0.0")
		runGit(t, git, workDir, "push", "-q", remoteDir, "HEAD:refs/heads/main", "--tags")
		runGit(t, git, workDir, "checkout", "-q", "-b", "feature")
		if err := os.WriteFile(filepath.Join(workDir, "feature.txt"), []byte("branch\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, git, workDir, "add", ".")
		runGit(t, git, workDir, "commit", "-q", "-m", "feature commit")
		runGit(t, git, workDir, "push", "-q", remoteDir, "HEAD:refs/heads/feature")
		runGit(t, git, workDir, "checkout", "-q", "main")
	}

	return "file://" + remoteDir, remoteDir, workDir
}

//nolint:paralleltest // Mutates globals.
func TestLocallyGitCMDClonesAndUpdatesSHA256Repos(t *testing.T) {
	modes := []struct {
		name   string
		bare   bool
		mirror bool
	}{
		{name: "mirror", bare: true, mirror: true},
		{name: "bare", bare: true, mirror: false},
		{name: "regular", bare: false, mirror: false},
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			git := requireGit(t)
			url, remoteDir, workDir := newSHA256Remote(t, git, true)
			l := types.Local{
				Path:       t.TempDir(),
				Structured: true,
				Bare:       mode.bare,
				Mirror:     mode.mirror,
				GitCMD:     true,
			}
			buf := captureLogs(t)

			if !Locally(testRepo(url), l, false) {
				t.Fatalf("initial clone failed, logs:\n%s", buf)
			}

			targetName := "example.com/owner/repo"
			if mode.bare || mode.mirror {
				targetName += ".git"
			}
			clonePath := filepath.Join(l.Path, targetName)

			if got := runGitOut(t, git, clonePath, "rev-parse", "--show-object-format"); got != "sha256" {
				t.Fatalf("object format = %q, want sha256", got)
			}

			// Push a second commit on main and verify update picks it up.
			if err := os.WriteFile(filepath.Join(workDir, "README.md"), []byte("updated sha256\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			runGit(t, git, workDir, "commit", "-q", "-am", "second commit")
			runGit(t, git, workDir, "push", "-q", remoteDir, "HEAD:refs/heads/main")

			if !Locally(testRepo(url), l, false) {
				t.Fatalf("update failed, logs:\n%s", buf)
			}

			if got := runGitOut(t, git, clonePath, "rev-list", "--count", "refs/heads/main"); got != "2" {
				t.Fatalf("main commit count after update = %q, want 2", got)
			}
			if got := runGitOut(t, git, clonePath, "rev-list", "--count", "refs/heads/feature"); got != "2" {
				t.Fatalf("feature commit count = %q, want 2", got)
			}
			if code := logger.GetExitCode(); code != 0 {
				t.Fatalf("exit code = %d, want 0, logs:\n%s", code, buf)
			}
		})
	}
}

//nolint:paralleltest // Mutates globals.
func TestLocallyGitCMDEmptyRemoteAndNotFoundParity(t *testing.T) {
	t.Run("empty remote on initial clone is warning", func(t *testing.T) {
		git := requireGit(t)
		url, _, _ := newSHA256Remote(t, git, false)
		l := testLocal(t, false)
		l.GitCMD = true
		buf := captureLogs(t)

		Locally(testRepo(url), l, false)

		if code := logger.GetExitCode(); code != 0 {
			t.Errorf("exit code = %d, want 0, logs:\n%s", code, buf)
		}
		if len(logLines(buf, "warn")) == 0 {
			t.Errorf("expected warning for empty remote, logs:\n%s", buf)
		}
	})

	t.Run("remote emptied after clone is error", func(t *testing.T) {
		git := requireGit(t)
		url, remoteDir, _ := newSHA256Remote(t, git, true)
		l := testLocal(t, false)
		l.GitCMD = true
		buf := captureLogs(t)

		if !Locally(testRepo(url), l, false) {
			t.Fatalf("initial SHA-256 backup failed, logs:\n%s", buf)
		}

		if err := os.RemoveAll(remoteDir); err != nil {
			t.Fatal(err)
		}
		runGit(t, git, "", "init", "--bare", "--object-format=sha256", "-q", remoteDir)

		got := Locally(testRepo(url), l, false)
		assertFailureLogged(t, buf, got, "remote repository is empty")
	})

	t.Run("missing repository fails without retries", func(t *testing.T) {
		requireGit(t)
		missing := "file://" + filepath.Join(t.TempDir(), "missing.git")
		l := testLocal(t, false)
		l.GitCMD = true
		buf := captureLogs(t)

		got := Locally(testRepo(missing), l, false)
		assertFailureLogged(t, buf, got)

		for _, line := range logLines(buf, "warn") {
			if strings.Contains(line, "retry") {
				t.Errorf("expected fail-fast for missing repo, got retry warning: %s", line)
			}
		}
	})
}

//nolint:paralleltest // Mutates git environment via requireGit.
func TestTempCloneAndRemotePushWithGitSupportsSHA256(t *testing.T) {
	git := requireGit(t)
	url, _, _ := newSHA256Remote(t, git, true)

	// Bare temp clone (used by S3 / AzureBlob / WebDAV).
	bareDir := filepath.Join(t.TempDir(), "bare.git")
	if err := TempCloneBareWithGit(testRepo(url), bareDir, false); err != nil {
		t.Fatalf("TempCloneBareWithGit() error = %v", err)
	}
	if got := runGitOut(t, git, bareDir, "rev-parse", "--show-object-format"); got != "sha256" {
		t.Fatalf("bare temp clone object format = %q, want sha256", got)
	}
	if got := runGitOut(t, git, bareDir, "tag"); got != "v1.0.0" {
		t.Fatalf("bare temp clone tags = %q, want v1.0.0", got)
	}

	// Empty SHA-256 repo returns ErrEmptyRemoteRepository.
	emptyURL, _, _ := newSHA256Remote(t, git, false)
	if err := TempCloneBareWithGit(testRepo(emptyURL), filepath.Join(t.TempDir(), "empty.git"), false); !errors.Is(err, transport.ErrEmptyRemoteRepository) {
		t.Fatalf("TempCloneBareWithGit(empty) error = %v, want ErrEmptyRemoteRepository", err)
	}

	// Working-tree temp clone + remote push (used by forge mirrors).
	workClone := filepath.Join(t.TempDir(), "mirror-work")
	if err := TempCloneWithGit(testRepo(url), workClone); err != nil {
		t.Fatalf("TempCloneWithGit() error = %v", err)
	}

	destDir := filepath.Join(t.TempDir(), "dest-sha256.git")
	runGit(t, git, "", "init", "--bare", "--object-format=sha256", "-q", destDir)

	if err := CreateRemotePushWithGit(workClone, types.GenRepo{Force: true}, "file://"+destDir, "", false); err != nil {
		t.Fatalf("CreateRemotePushWithGit() error = %v", err)
	}

	branches := runGitOut(t, git, destDir, "for-each-ref", "--format=%(refname)", "refs/heads")
	if !strings.Contains(branches, "refs/heads/main") || !strings.Contains(branches, "refs/heads/feature") {
		t.Fatalf("pushed branches = %q, want main and feature", branches)
	}
	if tags := runGitOut(t, git, destDir, "tag"); tags != "v1.0.0" {
		t.Fatalf("pushed tags = %q, want v1.0.0", tags)
	}
}

// copyFiles copies like the S3, Azure Blob and WebDAV uploads: files only.
func copyFiles(t *testing.T, src string) string {
	t.Helper()

	dst := filepath.Join(t.TempDir(), "restored")
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}

	return dst
}

//nolint:paralleltest // Mutates git environment via requireGit.
func TestTempCloneBareIsValidWithoutEmptyDirs(t *testing.T) {
	withGit := func(repo types.Repo, dir string) error {
		return TempCloneBareWithGit(repo, dir, false)
	}
	withLFS := func(repo types.Repo, dir string) error {
		repo.Origin.LFS = true
		_, err := TempCloneBare(repo, dir, false)
		return err
	}
	branch := func(*testing.T, string, string) {}
	missingHead := func(t *testing.T, git, remote string) {
		t.Helper()
		runGit(t, git, remote, "symbolic-ref", "HEAD", "refs/heads/gone")
	}
	onlyTag := func(t *testing.T, git, remote string) {
		t.Helper()
		runGit(t, git, remote, "tag", "-a", "-m", "v1", "v1", "main")
		runGit(t, git, remote, "update-ref", "-d", "refs/heads/main")
	}

	for _, tt := range []struct {
		name    string
		clone   func(types.Repo, string) error
		prepare func(t *testing.T, git, remote string)
	}{
		{"git command", withGit, branch},
		{"lfs", withLFS, branch},
		{"HEAD points to a missing branch", withGit, missingHead},
		{"only an annotated tag", withGit, onlyTag},
	} {
		t.Run(tt.name, func(t *testing.T) {
			git := requireGit(t)
			fakeGit(t, git)
			url, remote := newRemote(t, git, true)
			tt.prepare(t, git, remote)

			clone := filepath.Join(t.TempDir(), "clone")
			if err := tt.clone(testRepo(url), clone); err != nil {
				t.Fatal(err)
			}

			restored := copyFiles(t, clone)
			runGit(t, git, "", "--git-dir", restored, "fsck", "--strict")
			want := runGitOut(t, git, remote, "show-ref")
			if got := runGitOut(t, git, "", "--git-dir", restored, "show-ref"); got != want {
				t.Errorf("restored refs = %q, want %q", got, want)
			}
		})
	}
}

//nolint:paralleltest // Mutates git environment via requireGit.
func TestTempCloneBareLeavesZippedClonesAlone(t *testing.T) {
	git := requireGit(t)
	url, _ := newRemote(t, git, true)

	clone := filepath.Join(t.TempDir(), "clone")
	if err := TempCloneBareWithGit(testRepo(url), clone, true); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(clone, "refs", "heads", "main")); !os.IsNotExist(err) {
		t.Errorf("loose ref in a zipped clone: %v", err)
	}
}

// eagerGC makes gc --auto combine two packs already, and prune by default.
func eagerGC(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_COUNT", "2")
	t.Setenv("GIT_CONFIG_KEY_0", "gc.autoPackLimit")
	t.Setenv("GIT_CONFIG_VALUE_0", "1")
	t.Setenv("GIT_CONFIG_KEY_1", "gc.pruneExpire")
	t.Setenv("GIT_CONFIG_VALUE_1", "now")
}

//nolint:paralleltest // Mutates globals.
func TestLocallyGC(t *testing.T) {
	for _, mode := range []struct {
		name   string
		local  types.Local
		gitDir string
	}{
		{"mirror", types.Local{Mirror: true}, "repo.git"},
		{"bare", types.Local{Bare: true}, "repo.git"},
		{"regular", types.Local{}, "repo/.git"},
		{"mirror with git", types.Local{Mirror: true, GitCMD: true}, "repo.git"},
		{"regular with git", types.Local{GitCMD: true}, "repo/.git"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			git := requireGit(t)
			eagerGC(t)
			url, remote := newRemote(t, git, true)
			l := mode.local
			l.Path = t.TempDir()
			l.GC = true
			gitDir := filepath.Join(l.Path, mode.gitDir)
			buf := captureLogs(t)

			// the first run clones, the second one updates the packed repository
			for _, name := range []string{"one", "two"} {
				commit := runGitOut(t, git, remote, "commit-tree", "-p", "main", "-m", name, "main^{tree}")
				runGit(t, git, remote, "update-ref", "refs/heads/main", commit)
				runGit(t, git, remote, "branch", name, commit)
				runGit(t, git, remote, "tag", "-a", "-m", name, "v-"+name, commit)

				if !Locally(testRepo(url), l, false) {
					t.Fatalf("Locally() = false, want true, logs:\n%s", buf)
				}

				if _, err := os.Stat(filepath.Join(gitDir, "refs", "heads", "main")); !os.IsNotExist(err) {
					t.Errorf("run %s: main is still a loose ref: %v", name, err)
				}

				if packs, _ := filepath.Glob(filepath.Join(gitDir, "objects", "pack", "*.pack")); len(packs) != 1 {
					t.Errorf("run %s: packs = %v, want 1", name, packs)
				}

				got := runGitOut(t, git, gitDir, "show-ref")
				for _, ref := range strings.Split(runGitOut(t, git, remote, "show-ref"), "\n") {
					if !strings.Contains(got, ref) {
						t.Errorf("run %s: %q is missing in:\n%s", name, ref, got)
					}
				}
			}
		})
	}
}

//nolint:paralleltest // Mutates globals.
func TestLocallyGCKeepsForcePushedCommits(t *testing.T) {
	git := requireGit(t)
	eagerGC(t)
	url, remote := newRemote(t, git, true)
	l := testLocal(t, false)
	l.GC = true
	buf := captureLogs(t)

	base := runGitOut(t, git, remote, "rev-parse", "main")

	var commits []string
	for _, name := range []string{"one", "two"} {
		commit := runGitOut(t, git, remote, "commit-tree", "-p", base, "-m", name, "main^{tree}")
		runGit(t, git, remote, "update-ref", "refs/heads/main", commit)

		commits = append(commits, commit)

		if !Locally(testRepo(url), l, false) {
			t.Fatalf("Locally() = false, want true, logs:\n%s", buf)
		}
	}

	// nothing references the first commit anymore
	runGit(t, git, filepath.Join(l.Path, testRepoName), "cat-file", "-e", commits[0])
}

//nolint:paralleltest // Mutates globals.
func TestLocallyGCFailureIsWarning(t *testing.T) {
	git := requireGit(t)
	fakeGit(t, git, "pack-refs")
	url, _ := newRemote(t, git, true)
	l := testLocal(t, false)
	l.GC = true
	buf := captureLogs(t)

	if !Locally(testRepo(url), l, false) {
		t.Error("Locally() = false, want true")
	}

	if code := logger.GetExitCode(); code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}

	if warnings := logLines(buf, "warn"); len(warnings) != 1 || !strings.Contains(warnings[0], noSpaceMsg) {
		t.Errorf("warnings = %v, want one with %q", warnings, noSpaceMsg)
	}
}

//nolint:paralleltest // Mutates globals.
func TestLocallyGCOffOrDryRunChangesNothing(t *testing.T) {
	git := requireGit(t)
	url, _ := newRemote(t, git, true)
	l := testLocal(t, false)
	buf := captureLogs(t)

	Locally(testRepo(url), l, false) // without the option

	l.GC = true
	Locally(testRepo(url), l, true) // dry run

	if _, err := os.Stat(filepath.Join(l.Path, testRepoName, "refs", "heads", "main")); err != nil {
		t.Errorf("main is no longer a loose ref: %v", err)
	}

	if warnings := logLines(buf, "warn"); len(warnings) > 0 {
		t.Errorf("unexpected warnings: %v", warnings)
	}
}
