package gitcmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type Auth struct {
	Username string
	Password string
	SSHKey   string
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// envAuthHelper answers git's credential "get" request from the environment,
// so credentials never end up in URLs, command arguments or git config files.
const envAuthHelper = `!f() { test "$1" = get || return 0; printf 'username=%s\npassword=%s\n' "${GICKUP_GIT_USERNAME}" "${GICKUP_GIT_PASSWORD}"; }; f`

// Env passes the credentials through a credential helper instead of
// http.extraHeader. git lfs adds extra headers to object downloads as well,
// where the LFS server already provides its own Authorization header, and
// servers like gitlab.com reject the duplicate header with 400 Bad Request.
func (a *Auth) Env() []string {
	if a == nil || (a.Username == "" && a.Password == "" && a.SSHKey == "") {
		return nil
	}
	var env []string
	if a.Username != "" || a.Password != "" {
		env = append(env,
			"GICKUP_GIT_USERNAME="+a.Username,
			"GICKUP_GIT_PASSWORD="+a.Password,
			"GIT_CONFIG_COUNT=2",
			// The empty value resets helpers from system or global config,
			// so no other helper stores these credentials.
			"GIT_CONFIG_KEY_0=credential.helper",
			"GIT_CONFIG_VALUE_0=",
			"GIT_CONFIG_KEY_1=credential.helper",
			"GIT_CONFIG_VALUE_1="+envAuthHelper,
		)
	}
	if a.SSHKey != "" {
		env = append(env, fmt.Sprintf("GIT_SSH_COMMAND=ssh -i %s", shellQuote(a.SSHKey)))
	}
	return env
}

type GitCmd struct {
	CMD string
}

func New() (GitCmd, error) {
	cmd := exec.CommandContext(context.Background(), "git", "--version")
	err := cmd.Run()
	if err != nil {
		return GitCmd{}, errors.New("git is not installed")
	}

	return GitCmd{CMD: "git"}, nil
}

func NewLFS() (GitCmd, error) {
	cmd := exec.CommandContext(context.Background(), "git", "lfs")
	err := cmd.Run()
	if err != nil {
		return GitCmd{}, errors.New("git lfs is not installed")
	}

	return GitCmd{CMD: "git"}, nil
}

func (g GitCmd) Command(ctx context.Context, auth *Auth, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, g.CMD, args...)
	if authEnv := auth.Env(); len(authEnv) > 0 {
		cmd.Env = append(os.Environ(), authEnv...)
	}
	return cmd
}

// run executes cmd and, if it exits non-zero, returns git's own output as the
// error instead of a bare "exit status 128". The output is for humans only;
// callers must decide on success or failure by the error being non-nil.
func run(cmd *exec.Cmd, auth *Auth) error {
	output, err := cmd.CombinedOutput()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			msg := strings.TrimSuffix(string(output), "\n")
			if msg == "" {
				return err
			}
			// Credentials are passed via env and should never be echoed by git,
			// but this output ends up in logs, so make sure.
			if auth != nil && auth.Password != "" {
				msg = strings.ReplaceAll(msg, auth.Password, "***")
			}

			return fmt.Errorf("%s", msg)
		}
	}

	return err
}

// runOutput executes cmd capturing stdout and stderr separately so warnings on
// stderr (such as SSH host notices) do not pollute stdout parsing. On non-zero
// exit it returns git's output as the error with passwords redacted.
func runOutput(cmd *exec.Cmd, auth *Auth) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			msg := strings.TrimSuffix(stderr.String(), "\n")
			if msg == "" {
				msg = strings.TrimSuffix(stdout.String(), "\n")
			}
			if msg == "" {
				return "", err
			}
			if auth != nil && auth.Password != "" {
				msg = strings.ReplaceAll(msg, auth.Password, "***")
			}

			return "", fmt.Errorf("%s", msg)
		}

		return "", err
	}

	return stdout.String(), nil
}

func (g GitCmd) LsRemote(url string, auth *Auth) (string, error) {
	cmd := g.Command(context.Background(), auth, "ls-remote", "--", url)
	return runOutput(cmd, auth)
}

func (g GitCmd) Clone(url, reponame string, bare bool, mirror bool, auth *Auth) error {
	args := []string{"clone", url, reponame}
	if bare {
		args = append(args, "--bare")
	}
	if mirror {
		args = append(args, "--mirror")
	}
	cmd := g.Command(context.Background(), auth, args...)
	return run(cmd, auth)
}

func (g GitCmd) Pull(bare bool, mirror bool, repopath string, auth *Auth) error {
	var args []string
	if bare || mirror {
		args = []string{"-C", repopath, "fetch", "--all"}
	} else {
		args = []string{"-C", repopath, "pull", "--all"}
	}
	cmd := g.Command(context.Background(), auth, args...)
	return run(cmd, auth)
}

func (g GitCmd) Fetch(path string, auth *Auth) error {
	_, err := os.Stat(path)
	if err != nil {
		return err
	}
	args := []string{"-C", path, "fetch", "--all", "--tags"}
	cmd := g.Command(context.Background(), auth, args...)
	return run(cmd, auth)
}

func (g GitCmd) FetchRefs(path string, auth *Auth) error {
	_, err := os.Stat(path)
	if err != nil {
		return err
	}
	args := []string{"-C", path, "fetch", "origin", "+refs/*:refs/*", "--force"}
	cmd := g.Command(context.Background(), auth, args...)
	return run(cmd, auth)
}

// GC keeps the number of files small. Refs are packed on every run, but packs are
// only combined once there are more than 50, because that rewrites the repository.
func (g GitCmd) GC(path string) error {
	cmd := g.Command(context.Background(), nil, "-C", path, "pack-refs", "--all")
	if err := run(cmd, nil); err != nil {
		return err
	}

	// By default, gc --auto detaches and would be killed together with a container.
	cmd = g.Command(context.Background(), nil, "-C", path, "-c", "gc.autoDetach=false", "gc", "--auto", "--no-prune")
	return run(cmd, nil)
}

// KeepRefsDir writes a packed ref as a loose file when the bare repository at
// path has nothing in refs/. Uploads only copy files, and without refs/ Git
// doesn't recognize the repository.
func (g GitCmd) KeepRefsDir(path string) error {
	refsDir := filepath.Join(path, "refs")
	hasFile := false
	err := filepath.WalkDir(refsDir, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			hasFile = true
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil || hasFile {
		return err
	}

	output, err := runOutput(
		g.Command(context.Background(), nil, "-C", path, "for-each-ref", "--format=%(HEAD)%(objectname) %(refname)"),
		nil,
	)
	if err != nil {
		return err
	}

	// Prefer the default branch, marked with "*".
	refs := strings.Split(strings.TrimRight(output, "\n"), "\n")
	chosen := refs[0]
	for _, ref := range refs {
		if strings.HasPrefix(ref, "*") {
			chosen = ref
			break
		}
	}
	hash, name, ok := strings.Cut(strings.TrimLeft(chosen, "* "), " ")
	if !ok {
		return nil
	}

	file := filepath.Join(path, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, []byte(hash+"\n"), 0o644)
}

func (g GitCmd) TrackRemoteBranches(path string) error {
	_, err := os.Stat(path)
	if err != nil {
		return err
	}

	output, err := runOutput(
		g.Command(context.Background(), nil, "-C", path, "for-each-ref", "--format=%(refname:short)", "refs/remotes/origin"),
		nil,
	)
	if err != nil {
		return err
	}

	for _, remoteBranch := range strings.Split(strings.TrimSpace(output), "\n") {
		if remoteBranch == "" || remoteBranch == "origin/HEAD" {
			continue
		}

		branch, ok := strings.CutPrefix(remoteBranch, "origin/")
		if !ok || branch == "" {
			continue
		}

		existsCmd := g.Command(context.Background(), nil, "-C", path, "show-ref", "--verify", "--quiet", fmt.Sprintf("refs/heads/%s", branch))
		if existsCmd.Run() == nil {
			continue
		}

		if err := run(g.Command(context.Background(), nil, "-C", path, "branch", "--track", branch, remoteBranch), nil); err != nil {
			return err
		}
	}

	return nil
}

func (g GitCmd) SanitizeRemote(path, cleanURL string) error {
	if cleanURL == "" {
		return nil
	}
	if _, err := os.Stat(path); err != nil {
		return err
	}

	output, err := runOutput(g.Command(context.Background(), nil, "-C", path, "remote", "get-url", "--all", "origin"), nil)
	if err != nil {
		//nolint:nilerr // Missing origin remote is a no-op, matching sanitizeRemote.
		return nil
	}

	for _, u := range strings.Split(strings.TrimSpace(output), "\n") {
		if (strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://")) && strings.Contains(u, "@") {
			return run(g.Command(context.Background(), nil, "-C", path, "remote", "set-url", "origin", cleanURL), nil)
		}
	}

	return nil
}

func (g GitCmd) LFSFetch(path string, auth *Auth) error {
	_, err := os.Stat(path)
	if err != nil {
		return err
	}
	args := []string{"-C", path, "lfs", "fetch", "--all"}
	cmd := g.Command(context.Background(), auth, args...)
	return run(cmd, auth)
}

func (g GitCmd) MirrorPull(path string, auth *Auth) error {
	_, err := os.Stat(path)
	if err != nil {
		return err
	}
	args := []string{"-C", path, "pull", "--all", "--tags"}
	cmd := g.Command(context.Background(), auth, args...)
	return run(cmd, auth)
}

func (g GitCmd) NewRemote(name, url, path string) error {
	_, err := os.Stat(path)
	if err != nil {
		return err
	}
	args := []string{"-C", path, "remote", "add", name, url}
	cmd := g.Command(context.Background(), nil, args...)

	return run(cmd, nil)
}

func (g GitCmd) Push(path, remote string, auth *Auth) error {
	return g.PushWithOptions(path, remote, false, auth)
}

func (g GitCmd) PushWithOptions(path, remote string, force bool, auth *Auth) error {
	_, err := os.Stat(path)
	if err != nil {
		return err
	}
	branchArgs := []string{"-C", path, "push", "--all"}
	tagArgs := []string{"-C", path, "push", "--tags"}
	if force {
		branchArgs = append(branchArgs, "--force")
		tagArgs = append(tagArgs, "--force")
	}
	branchArgs = append(branchArgs, remote)
	tagArgs = append(tagArgs, remote)

	if err := run(g.Command(context.Background(), auth, branchArgs...), auth); err != nil {
		return err
	}
	return run(g.Command(context.Background(), auth, tagArgs...), auth)
}

func (g GitCmd) Checkout(path, branch string) error {
	_, err := os.Stat(path)
	if err != nil {
		return err
	}
	args := []string{"-C", path, "checkout", branch}
	cmd := g.Command(context.Background(), nil, args...)

	return run(cmd, nil)
}

func (g GitCmd) SSHPush(path, remote, key string) error {
	return g.SSHPushWithOptions(path, remote, key, false)
}

func (g GitCmd) SSHPushWithOptions(path, remote, key string, force bool) error {
	return g.PushWithOptions(path, remote, force, &Auth{SSHKey: key})
}
