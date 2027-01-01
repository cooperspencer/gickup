package gitcmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// failingGit returns a GitCmd whose "git" prints msg to stderr and exits 128.
func failingGit(t *testing.T, msg string) GitCmd {
	t.Helper()

	if runtime.GOOS == "windows" {
		t.Skip("uses shell scripts")
	}

	script := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho '"+msg+"' >&2\nexit 128\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	return GitCmd{CMD: script}
}

func TestWrappersReturnGitStderr(t *testing.T) {
	t.Parallel()

	const msg = "fatal: write error: No space left on device"

	g := failingGit(t, msg)
	dir := t.TempDir()

	calls := map[string]func() error{
		"LsRemote": func() error {
			_, err := g.LsRemote("https://example.com/r.git", nil)
			return err
		},
		"Clone":               func() error { return g.Clone("https://example.com/r.git", dir, true, true, nil) },
		"Pull":                func() error { return g.Pull(true, true, dir, nil) },
		"Fetch":               func() error { return g.Fetch(dir, nil) },
		"FetchRefs":           func() error { return g.FetchRefs(dir, nil) },
		"TrackRemoteBranches": func() error { return g.TrackRemoteBranches(dir) },
		"LFSFetch":            func() error { return g.LFSFetch(dir, nil) },
		"MirrorPull":          func() error { return g.MirrorPull(dir, nil) },
		"NewRemote":           func() error { return g.NewRemote("origin", "https://example.com/r.git", dir) },
		"Push":                func() error { return g.Push(dir, "origin", nil) },
		"Checkout":            func() error { return g.Checkout(dir, "main") },
		"SSHPush":             func() error { return g.SSHPush(dir, "origin", "/tmp/id_rsa") },
	}

	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := call()
			if err == nil {
				t.Fatal("expected an error")
			}

			if err.Error() != msg {
				t.Errorf("error = %q, want %q", err.Error(), msg)
			}
		})
	}
}

func TestWrapperErrorDoesNotLeakPassword(t *testing.T) {
	t.Parallel()

	g := failingGit(t, "fatal: unable to access 'https://user:s3cretpw@example.com/r.git/': denied")

	err := g.Fetch(t.TempDir(), &Auth{Username: "user", Password: "s3cretpw"})
	if err == nil {
		t.Fatal("expected an error")
	}

	if strings.Contains(err.Error(), "s3cretpw") {
		t.Errorf("password leaked into error: %q", err.Error())
	}

	if !strings.Contains(err.Error(), "denied") {
		t.Errorf("git's message was lost: %q", err.Error())
	}
}

func expectedAuthEnv(username, password string) []string {
	return []string{
		"GICKUP_GIT_USERNAME=" + username,
		"GICKUP_GIT_PASSWORD=" + password,
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=credential.helper",
		"GIT_CONFIG_VALUE_0=",
		"GIT_CONFIG_KEY_1=credential.helper",
		"GIT_CONFIG_VALUE_1=" + envAuthHelper,
	}
}

func TestAuth_Env_Nil(t *testing.T) {
	t.Parallel()

	var auth *Auth
	if got := auth.Env(); got != nil {
		t.Fatalf("expected nil env for nil Auth, got %v", got)
	}
}

func TestAuth_Env_Empty(t *testing.T) {
	t.Parallel()

	auth := &Auth{Username: "", Password: ""}
	if got := auth.Env(); got != nil {
		t.Fatalf("expected nil env for empty Auth, got %v", got)
	}
}

func TestAuth_Env_GitHubApp(t *testing.T) {
	t.Parallel()

	auth := &Auth{
		Username: "x-access-token",
		Password: "test-token",
	}

	env := auth.Env()
	expectedEnv := expectedAuthEnv("x-access-token", "test-token")

	if !reflect.DeepEqual(env, expectedEnv) {
		t.Fatalf("auth.Env() = %v, want %v", env, expectedEnv)
	}
}

func TestAuth_Env_UserPassword(t *testing.T) {
	t.Parallel()

	auth := &Auth{
		Username: "octocat",
		Password: "secretpassword456",
	}

	env := auth.Env()
	expectedEnv := expectedAuthEnv("octocat", "secretpassword456")

	if !reflect.DeepEqual(env, expectedEnv) {
		t.Fatalf("auth.Env() = %v, want %v", env, expectedEnv)
	}
}

func TestGitCmd_Command_WithoutAuth(t *testing.T) {
	t.Parallel()

	g := GitCmd{CMD: "git"}
	cmd := g.Command(context.Background(), nil, "status")

	if cmd.Path != "git" && !strings.HasSuffix(cmd.Path, "git") && !strings.HasSuffix(cmd.Path, "git.exe") {
		t.Errorf("cmd.Path = %q, want 'git'", cmd.Path)
	}
	if !reflect.DeepEqual(cmd.Args, []string{"git", "status"}) {
		t.Errorf("cmd.Args = %v, want ['git', 'status']", cmd.Args)
	}
	if cmd.Env != nil {
		t.Errorf("cmd.Env for nil Auth = %v, want nil", cmd.Env)
	}
}

func TestGitCmd_Command_WithAuth(t *testing.T) {
	t.Parallel()

	g := GitCmd{CMD: "git"}
	auth := &Auth{Username: "x-access-token", Password: "test-token"}
	cmd := g.Command(context.Background(), auth, "clone", "https://github.com/owner/repo.git", "/tmp/repo")

	if cmd.Env == nil {
		t.Fatal("cmd.Env is nil, want environment variables with auth config")
	}

	present := make(map[string]bool, len(cmd.Env))
	for _, e := range cmd.Env {
		present[e] = true
	}
	for _, want := range expectedAuthEnv("x-access-token", "test-token") {
		if !present[want] {
			t.Errorf("cmd.Env missing %q, env = %v", want, cmd.Env)
		}
	}

	// Verify the URL in cmd.Args does NOT contain token
	for _, arg := range cmd.Args {
		if strings.Contains(arg, "test-token") {
			t.Errorf("token leaked into command arguments: %q", arg)
		}
	}
}

func TestGitCmd_CloneCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		url      string
		reponame string
		bare     bool
		mirror   bool
		auth     *Auth
		wantArgs []string
		wantAuth bool
	}{
		{
			name:     "regular clone without auth",
			url:      "https://github.com/owner/repo.git",
			reponame: "/tmp/repo",
			bare:     false,
			mirror:   false,
			auth:     nil,
			wantArgs: []string{"git", "clone", "https://github.com/owner/repo.git", "/tmp/repo"},
			wantAuth: false,
		},
		{
			name:     "bare clone with token",
			url:      "https://github.com/owner/repo.git",
			reponame: "/tmp/repo.git",
			bare:     true,
			mirror:   false,
			auth:     &Auth{Username: "x-access-token", Password: "my-token"},
			wantArgs: []string{"git", "clone", "https://github.com/owner/repo.git", "/tmp/repo.git", "--bare"},
			wantAuth: true,
		},
		{
			name:     "mirror clone with user/pass",
			url:      "https://github.com/owner/repo.git",
			reponame: "/tmp/repo.git",
			bare:     true,
			mirror:   true,
			auth:     &Auth{Username: "user", Password: "pass"},
			wantArgs: []string{"git", "clone", "https://github.com/owner/repo.git", "/tmp/repo.git", "--bare", "--mirror"},
			wantAuth: true,
		},
	}

	g := GitCmd{CMD: "git"}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			args := []string{"clone", tt.url, tt.reponame}
			if tt.bare {
				args = append(args, "--bare")
			}
			if tt.mirror {
				args = append(args, "--mirror")
			}
			cmd := g.Command(context.Background(), tt.auth, args...)

			if !reflect.DeepEqual(cmd.Args, tt.wantArgs) {
				t.Errorf("cmd.Args = %v, want %v", cmd.Args, tt.wantArgs)
			}

			if tt.wantAuth && cmd.Env == nil {
				t.Error("cmd.Env is nil, want auth environment")
			}
			if !tt.wantAuth && cmd.Env != nil {
				t.Errorf("cmd.Env = %v, want nil", cmd.Env)
			}

			for _, arg := range cmd.Args {
				if strings.Contains(arg, "@") {
					t.Errorf("URL in arguments contains credentials: %s", arg)
				}
			}
		})
	}
}

func TestGitCmd_PullCommand(t *testing.T) {
	t.Parallel()

	g := GitCmd{CMD: "git"}
	auth := &Auth{Username: "x-access-token", Password: "test-token"}

	// Bare/mirror fetch
	bareArgs := []string{"-C", "/tmp/repo.git", "fetch", "--all"}
	bareCmd := g.Command(context.Background(), auth, bareArgs...)
	wantBareArgs := []string{"git", "-C", "/tmp/repo.git", "fetch", "--all"}
	if !reflect.DeepEqual(bareCmd.Args, wantBareArgs) {
		t.Errorf("bareCmd.Args = %v, want %v", bareCmd.Args, wantBareArgs)
	}
	if bareCmd.Env == nil {
		t.Error("bareCmd.Env is nil, want auth environment")
	}

	// Non-bare pull
	pullArgs := []string{"-C", "/tmp/repo", "pull", "--all"}
	pullCmd := g.Command(context.Background(), auth, pullArgs...)
	wantPullArgs := []string{"git", "-C", "/tmp/repo", "pull", "--all"}
	if !reflect.DeepEqual(pullCmd.Args, wantPullArgs) {
		t.Errorf("pullCmd.Args = %v, want %v", pullCmd.Args, wantPullArgs)
	}
	if pullCmd.Env == nil {
		t.Error("pullCmd.Env is nil, want auth environment")
	}
}

func TestGitCmd_LFSFetchCommand(t *testing.T) {
	t.Parallel()

	g := GitCmd{CMD: "git"}
	auth := &Auth{Username: "x-access-token", Password: "test-token"}

	lfsArgs := []string{"-C", "/tmp/repo.git", "lfs", "fetch", "--all"}
	cmd := g.Command(context.Background(), auth, lfsArgs...)
	wantArgs := []string{"git", "-C", "/tmp/repo.git", "lfs", "fetch", "--all"}

	if !reflect.DeepEqual(cmd.Args, wantArgs) {
		t.Errorf("cmd.Args = %v, want %v", cmd.Args, wantArgs)
	}
	if cmd.Env == nil {
		t.Fatal("cmd.Env is nil, want auth environment for LFS fetch")
	}

	foundHelper := false
	for _, e := range cmd.Env {
		if e == "GIT_CONFIG_VALUE_1="+envAuthHelper {
			foundHelper = true
		}
		// git lfs would add an extra header to object downloads next to the
		// Authorization header from the LFS batch response.
		if strings.Contains(e, "http.extraHeader") {
			t.Errorf("cmd.Env sets http.extraHeader, which breaks LFS object downloads: %q", e)
		}
	}
	if !foundHelper {
		t.Error("cmd.Env does not contain the credential helper for LFS fetch")
	}
}

func TestGitCmd_CheckoutCommand(t *testing.T) {
	t.Parallel()

	g := GitCmd{CMD: "git"}

	// Checkout must scope the command to the repo path with -C, otherwise
	// git runs against the process's cwd instead of the cloned repo.
	checkoutArgs := []string{"-C", "/tmp/repo", "checkout", "main"}
	cmd := g.Command(context.Background(), nil, checkoutArgs...)
	wantArgs := []string{"git", "-C", "/tmp/repo", "checkout", "main"}

	if !reflect.DeepEqual(cmd.Args, wantArgs) {
		t.Errorf("cmd.Args = %v, want %v", cmd.Args, wantArgs)
	}
}

func TestGitCmd_LocalCommandsHaveNoAuth(t *testing.T) {
	t.Parallel()

	g := GitCmd{CMD: "git"}

	// Checkout should have no auth
	checkoutCmd := g.Command(context.Background(), nil, "checkout", "main")
	if checkoutCmd.Env != nil {
		t.Errorf("checkoutCmd.Env = %v, want nil", checkoutCmd.Env)
	}

	// NewRemote should have no auth
	remoteCmd := g.Command(context.Background(), nil, "-C", "/tmp/repo", "remote", "add", "origin", "https://github.com/owner/repo.git")
	if remoteCmd.Env != nil {
		t.Errorf("remoteCmd.Env = %v, want nil", remoteCmd.Env)
	}
}

func TestAuthEnvQuotesSSHKey(t *testing.T) {
	t.Parallel()

	auth := &Auth{SSHKey: "/tmp/my keys/id's_rsa"}
	env := auth.Env()
	if len(env) != 1 {
		t.Fatalf("env = %v, want 1 entry", env)
	}
	want := `GIT_SSH_COMMAND=ssh -i '/tmp/my keys/id'\''s_rsa'`
	if env[0] != want {
		t.Fatalf("env[0] = %q, want %q", env[0], want)
	}
}

func TestPushWithOptionsForceAndTags(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses shell scripts")
	}

	dir := t.TempDir()
	logFile := filepath.Join(dir, "args.log")
	script := filepath.Join(dir, "git")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"$@\" >> '"+logFile+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	g := GitCmd{CMD: script}
	if err := g.PushWithOptions(dir, "origin", true, nil); err != nil {
		t.Fatalf("PushWithOptions() error = %v", err)
	}

	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d git invocations (%v), want 2 (--all and --tags)", len(lines), lines)
	}
	if !strings.Contains(lines[0], "push --all --force origin") || !strings.Contains(lines[1], "push --tags --force origin") {
		t.Fatalf("unexpected git push invocations: %v", lines)
	}
}

func TestLsRemoteIgnoresStderrWarningsAndRedactsPassword(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses shell scripts")
	}

	dir := t.TempDir()
	warnScript := filepath.Join(dir, "git-warn")
	if err := os.WriteFile(warnScript, []byte("#!/bin/sh\necho 'Warning: Permanently added host' >&2\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	g := GitCmd{CMD: warnScript}
	out, err := g.LsRemote("git@example.com:org/empty.git", nil)
	if err != nil {
		t.Fatalf("LsRemote() error = %v", err)
	}
	if strings.TrimSpace(out) != "" {
		t.Fatalf("LsRemote() stdout = %q, want empty string", out)
	}

	failGit := failingGit(t, "fatal: could not read from https://user:topsecret@example.com/r.git")
	_, err = failGit.LsRemote("https://example.com/r.git", &Auth{Username: "user", Password: "topsecret"})
	if err == nil {
		t.Fatal("expected error from failing LsRemote")
	}
	if strings.Contains(err.Error(), "topsecret") {
		t.Fatalf("password leaked in LsRemote error: %q", err.Error())
	}
}

func TestSanitizeRemoteRewritesCredentialURL(t *testing.T) {
	t.Parallel()

	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}

	dir := t.TempDir()
	runRealGit := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), gitPath, args...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	runRealGit("init", "--bare", "--object-format=sha256", "-q", dir)
	runRealGit("-C", dir, "remote", "add", "origin", "https://xyz:old-token@example.com/org/repo.git")

	g := GitCmd{CMD: gitPath}
	if err := g.SanitizeRemote(dir, "https://example.com/org/repo.git"); err != nil {
		t.Fatalf("SanitizeRemote() error = %v", err)
	}

	got := runRealGit("-C", dir, "remote", "get-url", "origin")
	if got != "https://example.com/org/repo.git" {
		t.Fatalf("origin URL = %q, want clean URL", got)
	}
}

func TestTrackRemoteBranchesAndFetchRefsWithSHA256(t *testing.T) {
	t.Parallel()

	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}

	runRealGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), gitPath, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_GLOBAL="+os.DevNull,
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	root := t.TempDir()
	remoteDir := filepath.Join(root, "remote.git")
	workDir := filepath.Join(root, "work")
	runRealGit("", "init", "--bare", "--object-format=sha256", "-q", remoteDir)
	runRealGit("", "init", "-b", "main", "--object-format=sha256", "-q", workDir)
	if err := os.WriteFile(filepath.Join(workDir, "README.md"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runRealGit(workDir, "add", ".")
	runRealGit(workDir, "commit", "-q", "-m", "init")
	runRealGit(workDir, "push", "-q", remoteDir, "HEAD:refs/heads/main")
	runRealGit(workDir, "checkout", "-q", "-b", "feature")
	if err := os.WriteFile(filepath.Join(workDir, "feature.txt"), []byte("feat\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runRealGit(workDir, "add", ".")
	runRealGit(workDir, "commit", "-q", "-m", "feature")
	runRealGit(workDir, "push", "-q", remoteDir, "HEAD:refs/heads/feature")
	runRealGit("", "-C", remoteDir, "symbolic-ref", "HEAD", "refs/heads/main")

	g := GitCmd{CMD: gitPath}

	// Regular clone + TrackRemoteBranches creates local branch for feature.
	cloneDir := filepath.Join(root, "clone")
	if err := g.Clone("file://"+remoteDir, cloneDir, false, false, nil); err != nil {
		t.Fatalf("Clone() error = %v", err)
	}
	if err := g.TrackRemoteBranches(cloneDir); err != nil {
		t.Fatalf("TrackRemoteBranches() error = %v", err)
	}
	branches := runRealGit(cloneDir, "branch", "--format=%(refname:short)")
	if !strings.Contains(branches, "main") || !strings.Contains(branches, "feature") {
		t.Fatalf("local branches = %q, want both main and feature", branches)
	}

	// Bare clone + new commit + FetchRefs updates refs/heads/main.
	bareDir := filepath.Join(root, "bare.git")
	if err := g.Clone("file://"+remoteDir, bareDir, true, false, nil); err != nil {
		t.Fatalf("bare Clone() error = %v", err)
	}
	runRealGit(workDir, "checkout", "-q", "main")
	if err := os.WriteFile(filepath.Join(workDir, "README.md"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runRealGit(workDir, "commit", "-q", "-am", "v2")
	runRealGit(workDir, "push", "-q", remoteDir, "HEAD:refs/heads/main")

	if err := g.FetchRefs(bareDir, nil); err != nil {
		t.Fatalf("FetchRefs() error = %v", err)
	}
	if got := runRealGit(bareDir, "rev-list", "--count", "refs/heads/main"); got != "2" {
		t.Fatalf("bare main commit count = %q, want 2", got)
	}
}

func realGit(t *testing.T, dir string, args ...string) string {
	t.Helper()

	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestPushSendsTagsWhenABranchIsRejected(t *testing.T) {
	t.Parallel()

	g, err := New()
	if err != nil {
		t.Skip("git is not installed")
	}

	source, destination := t.TempDir(), t.TempDir()
	realGit(t, destination, "init", "-q", "--bare")
	realGit(t, source, "init", "-q", "-b", "main")
	realGit(t, source, "remote", "add", "destination", destination)
	realGit(t, source, "commit", "-q", "--allow-empty", "-m", "first")
	realGit(t, source, "push", "-q", "destination", "main")
	realGit(t, source, "commit", "-q", "--allow-empty", "--amend", "-m", "rewritten")
	realGit(t, source, "tag", "v1")

	if err := g.Push(source, "destination", nil); err == nil {
		t.Fatal("Push() error = nil, want the rejected branch")
	}
	if got := realGit(t, destination, "tag"); got != "v1" {
		t.Fatalf("destination tags = %q, want v1", got)
	}
}

func TestTrackRemoteBranchesUpdatesExistingBranches(t *testing.T) {
	t.Parallel()

	g, err := New()
	if err != nil {
		t.Skip("git is not installed")
	}

	source, backup := t.TempDir(), filepath.Join(t.TempDir(), "backup")
	realGit(t, source, "init", "-q", "-b", "main")
	realGit(t, source, "commit", "-q", "--allow-empty", "-m", "first")
	realGit(t, source, "branch", "dev")

	if err := g.Clone(source, backup, false, false, nil); err != nil {
		t.Fatal(err)
	}
	if err := g.TrackRemoteBranches(backup); err != nil {
		t.Fatal(err)
	}

	realGit(t, source, "checkout", "-q", "dev")
	realGit(t, source, "commit", "-q", "--allow-empty", "-m", "second")

	if err := g.Pull(false, false, backup, nil); err != nil {
		t.Fatal(err)
	}
	if err := g.TrackRemoteBranches(backup); err != nil {
		t.Fatal(err)
	}

	if got, want := realGit(t, backup, "rev-parse", "dev"), realGit(t, source, "rev-parse", "dev"); got != want {
		t.Fatalf("dev in the backup = %s, want %s", got, want)
	}
	if got := realGit(t, backup, "branch", "--show-current"); got != "main" {
		t.Fatalf("checked-out branch = %q, want main", got)
	}
}
