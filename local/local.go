package local

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cooperspencer/gickup/gitcmd"
	"github.com/cooperspencer/gickup/logger"
	"github.com/cooperspencer/gickup/types"
	"github.com/cooperspencer/gickup/zip"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/melbahja/goph"
	"github.com/rs/zerolog"
	gossh "golang.org/x/crypto/ssh"
)

// retryDelay is the pause between failed attempts; tests shorten it.
var retryDelay = 5 * time.Second

// tokenAuth returns the HTTP basic auth for a repo that authenticates via token.
func tokenAuth(repo types.Repo) *http.BasicAuth {
	if repo.Token == "" {
		return nil
	}
	if repo.NoTokenUser {
		return &http.BasicAuth{
			Username: "x-access-token",
			Password: repo.Token,
		}
	}
	username := repo.Origin.User
	if username == "" {
		username = repo.Origin.Username
	}
	if username == "" {
		username = "x-access-token"
	}
	return &http.BasicAuth{
		Username: username,
		Password: repo.Token,
	}
}

func toGitCmdAuth(auth transport.AuthMethod) *gitcmd.Auth {
	if basicAuth, ok := auth.(*http.BasicAuth); ok && basicAuth != nil {
		return &gitcmd.Auth{
			Username: basicAuth.Username,
			Password: basicAuth.Password,
		}
	}
	return nil
}

func repoGitCmdAuth(repo types.Repo, auth transport.AuthMethod) *gitcmd.Auth {
	if repo.Origin.SSH {
		if repo.Origin.SSHKey == "" {
			return nil
		}
		return &gitcmd.Auth{SSHKey: repo.Origin.SSHKey}
	}
	return toGitCmdAuth(auth)
}

func newGitCmd(lfs bool) (gitcmd.GitCmd, error) {
	if lfs {
		return gitcmd.NewLFS()
	}
	return gitcmd.New()
}

// Locally TODO.
func Locally(repo types.Repo, l types.Local, dry bool) bool {
	sub := logger.CreateSubLogger("stage", "locally", "path", l.Path)
	useGit := l.LFS || l.GitCMD
	var gitc gitcmd.GitCmd
	if useGit || l.GC {
		g, err := newGitCmd(l.LFS)
		if err != nil {
			sub.Error().
				Msg(err.Error())
			return false
		}
		gitc = g
	}
	date := time.Now()

	if l.Structured {
		repo.Name = path.Join(repo.Hoster, repo.Owner, repo.Name)
	}

	if l.Bare || l.Mirror {
		repo.Name += ".git"
	}

	if l.Keep > 0 {
		repo.Name = path.Join(repo.Name, fmt.Sprint(date.Unix()))
	}

	_, err := os.Stat(l.Path)
	if os.IsNotExist(err) {
		if dry {
			err = nil
		} else {
			if err = os.MkdirAll(l.Path, 0o777); err != nil {
				sub.Error().
					Msg(err.Error())

				return false
			}

			_, err = os.Stat(l.Path)
		}
	}

	if err != nil {
		sub.Error().
			Msg(err.Error())

		return false
	}

	tries := 5

	var auth transport.AuthMethod

	switch {
	case repo.Origin.SSH:
		if !useGit {
			if repo.Origin.SSHKey == "" {
				home := os.Getenv("HOME")
				repo.Origin.SSHKey = path.Join(home, ".ssh", "id_rsa")
			}

			auth, err = ssh.NewPublicKeysFromFile("git", repo.Origin.SSHKey, "")
			if err != nil {
				sub.Error().
					Msg(err.Error())

				return false
			}
		}
	case repo.Token != "":
		auth = tokenAuth(repo)
	case repo.Origin.Username != "" && repo.Origin.Password != "":
		auth = &http.BasicAuth{
			Username: repo.Origin.Username,
			Password: repo.Origin.Password,
		}
	}

	for x := 1; x <= tries; x++ {
		stat, err := os.Stat(filepath.Join(l.Path, repo.Name))
		if err != nil && !os.IsNotExist(err) {
			sub.Error().
				Str("repo", repo.Name).
				Msg(err.Error())

			return false
		}
		if os.IsNotExist(err) {
			sub.Info().
				Msgf("cloning %s", types.Green(repo.Name))

			err := cloneRepository(repo, auth, dry, l, gitc, sub)
			if err != nil {
				// Stays a warning on purpose (upstream #310, owner decision): nothing was
				// backed up before, so nothing is lost, and it must not fail the run.
				// Matched by go-git's typed error, never by text. Checked first so the
				// errors below can't claim it. An empty remote on update is an error.
				if errors.Is(err, transport.ErrEmptyRemoteRepository) {
					sub.Warn().
						Str("repo", repo.Name).
						Msg(err.Error())

					break
				}

				if errors.Is(err, transport.ErrRepositoryNotFound) {
					sub.Error().
						Str("repo", repo.Name).
						Msg(err.Error())

					return false
				}
				if x == tries {
					sub.Error().
						Str("repo", repo.Name).
						Msg(err.Error())

					return false
				}

				if strings.Contains(err.Error(), "ERR access denied or repository not exported") {
					sub.Error().
						Str("repo", repo.Name).Err(err).
						Msgf("%s doesn't exist.", repo.Name)

					return false
				}

				/*
					err = os.RemoveAll(filepath.Join(l.Path, repo.Name))
					if err != nil {
						dir, _ := filepath.Abs(filepath.Join(l.Path, repo.Name))
						sub.Warn().
							Str("repo", repo.Name).Err(err).
							Msgf("couldn't remove %s", types.Red(dir))
					}
				*/

				sub.Warn().Str("repo", repo.Name).Err(err).
					Msgf("retry %s from %s", types.Red(x), types.Red(tries))

				time.Sleep(retryDelay)

				continue
			}
		} else {
			if !stat.IsDir() {
				sub.Error().
					Str("repo", repo.Name).
					Msgf("%s is a file", types.Red(repo.Name))

				return false
			}

			sub.Info().
				Msgf("opening %s locally", types.Green(repo.Name))

			err := updateRepository(repo, auth, dry, l, gitc, sub)
			if err != nil {
				switch {
				case errors.Is(err, git.NoErrAlreadyUpToDate):
					sub.Info().
						Msg(err.Error())
				case errors.Is(err, transport.ErrEmptyRemoteRepository):
					// The directory exists, so the repo was backed up before: an empty
					// remote now means it was wiped upstream. Never a warning, no retries.
					sub.Error().
						Str("repo", repo.Name).Err(err).
						Msg("remote was backed up before but is empty now")

					return false
				case x == tries:
					sub.Error().
						Str("repo", repo.Name).
						Msg(err.Error())

					return false
				default:
					sub.Warn().
						Str("repo", repo.Name).Err(err).
						Msgf("retry %s from %s", types.Red(x), types.Red(tries))

					time.Sleep(retryDelay)

					continue
				}
			}
		}

		if repo.Description != "" && !dry {
			gitDir := filepath.Join(l.Path, repo.Name)
			if !l.Bare && !l.Mirror {
				gitDir = filepath.Join(gitDir, ".git")
			}

			if err := os.WriteFile(filepath.Join(gitDir, "description"), []byte(repo.Description+"\n"), 0o644); err != nil {
				sub.Error().
					Str("repo", repo.Name).
					Msg(err.Error())
			}
		}

		if l.GC && !dry {
			if err := gitc.GC(filepath.Join(l.Path, repo.Name)); err != nil {
				sub.Warn().
					Str("repo", repo.Name).Err(err).
					Msg("git gc failed")
			}
		}

		if len(repo.Issues) > 0 {
			_, err := os.Stat(filepath.Join(l.Path, fmt.Sprintf("%s.issues", repo.Name)))
			if os.IsNotExist(err) && !dry {
				if err := os.MkdirAll(filepath.Join(l.Path, fmt.Sprintf("%s.issues", repo.Name)), 0o777); err != nil {
					sub.Error().
						Msg(err.Error())
				}
			}
			issuesDir, err := filepath.Abs(filepath.Join(l.Path, fmt.Sprintf("%s.issues", repo.Name)))
			if err != nil {
				sub.Error().
					Msg(err.Error())
			} else {
				sub.Info().Str("repo", repo.Name).Msg("backing up issues")
				if !dry {
					for k, v := range repo.Issues {
						jsonData, err := json.Marshal(v)
						if err != nil {
							sub.Error().
								Msg(err.Error())
						} else {
							err = os.WriteFile(filepath.Join(issuesDir, fmt.Sprintf("%s.json", k)), jsonData, 0o644)
							if err != nil {
								sub.Error().
									Msg(err.Error())
							}
						}
					}
				}
			}
		}

		if l.Zip {
			tozip := []string{filepath.Join(l.Path, repo.Name)}

			if len(repo.Issues) > 0 {
				tozip = append(tozip, filepath.Join(l.Path, fmt.Sprintf("%s.issues", repo.Name)))
			}
			sub.Info().
				Msgf("zipping %s", types.Green(repo.Name))

			if _, err := os.Stat(fmt.Sprintf("%s.zip", filepath.Join(l.Path, repo.Name))); !os.IsNotExist(err) {
				sub.Warn().Str("repo", repo.Name).Msgf("will overwrite %s.zip", filepath.Join(l.Path, repo.Name))
			}

			// zip.Zip writes the archive and then deletes the zipped directories.
			if !dry {
				err := zip.Zip(filepath.Join(l.Path, repo.Name), tozip)
				if err != nil {
					sub.Error().
						Str("repo", repo.Name).
						Msg(err.Error())

					return false
				}
			}
		}

		if l.Keep > 0 && !dry {
			if err := pruneOldBackupsWithLogger(filepath.Dir(filepath.Join(l.Path, repo.Name)), repo.Name, l, sub); err != nil {
				sub.Error().
					Str("repo", repo.Name).Msg(err.Error())

				return false
			}
		}

		break
	}

	return true
}

// pruneOldBackups enforces l.Keep by removing the oldest timestamped backups
func pruneOldBackups(parentdir string, repoName string, l types.Local) error {
	return pruneOldBackupsWithLogger(parentdir, repoName, l, logger.CreateSubLogger("stage", "locally", "path", l.Path))
}

func pruneOldBackupsWithLogger(parentdir string, repoName string, l types.Local, sub zerolog.Logger) error {
	files, err := os.ReadDir(parentdir)
	if err != nil {
		return err
	}

	// A backup generation is the "<timestamp>" directory plus "<timestamp>.<something>"
	// (like "<timestamp>.issues")
	// They are grouped by their timestamp so that together they only count as one backup against l.Keep.
	generations := map[int64][]string{}
	for _, file := range files {
		stamp, _, _ := strings.Cut(file.Name(), ".")

		ts, err := strconv.ParseInt(stamp, 10, 64)
		if err != nil {
			sub.Warn().
				Str("repo", repoName).
				Msgf("couldn't parse timestamp! %s", types.Red(file.Name()))
			continue
		}
		generations[ts] = append(generations[ts], file.Name())
	}

	if len(generations) <= l.Keep {
		return nil
	}

	stamps := make([]int64, 0, len(generations))
	for ts := range generations {
		stamps = append(stamps, ts)
	}
	sort.Slice(stamps, func(i, j int) bool { return stamps[i] > stamps[j] })

	for _, ts := range stamps[l.Keep:] {
		for _, file := range generations[ts] {
			sub.Info().
				Msgf("removing %s", types.Red(filepath.Join(parentdir, file)))
			err := os.RemoveAll(filepath.Join(parentdir, file))
			if err != nil {
				sub.Warn().
					Str("repo", repoName).Msg(err.Error())
			}
		}
	}

	return nil
}

func sanitizeRemote(r *git.Repository, cleanURL string) error {
	if cleanURL == "" {
		return nil
	}
	cfg, err := r.Config()
	if err != nil {
		return err
	}
	rem, ok := cfg.Remotes["origin"]
	if !ok || rem == nil {
		return nil
	}
	changed := false
	for i, u := range rem.URLs {
		if (strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://")) && strings.Contains(u, "@") {
			rem.URLs[i] = cleanURL
			changed = true
		}
	}
	if changed {
		return r.SetConfig(cfg)
	}
	return nil
}

func updateRepository(repo types.Repo, auth transport.AuthMethod, dry bool, l types.Local, gitc gitcmd.GitCmd, sub zerolog.Logger) error {
	if dry {
		return nil
	}

	repoPath := filepath.Join(l.Path, repo.Name)
	useGit := l.LFS || l.GitCMD

	if useGit {
		if _, err := os.Stat(repoPath); err != nil {
			return err
		}

		cmdAuth := repoGitCmdAuth(repo, auth)

		if !repo.Origin.SSH && repo.URL != "" {
			if err := gitc.SanitizeRemote(repoPath, repo.URL); err != nil {
				sub.Warn().Str("repo", repo.Name).Msgf("could not sanitize remote: %s", err)
			}
		}

		// `git fetch` exits 0 against a remote that was emptied, so ask for the refs.
		// Only the empty-remote answer counts here; any other listing error is left
		// to the fetch below to decide.
		remoteURL := repo.URL
		if repo.Origin.SSH {
			remoteURL = repo.SSHURL
		}

		if listErr := listRemoteWithGit(gitc, remoteURL, cmdAuth); errors.Is(listErr, transport.ErrEmptyRemoteRepository) {
			return listErr
		}

		sub.Info().
			Msgf("pulling %s", types.Green(repo.Name))

		if err := gitc.Pull(l.Bare, l.Mirror, repoPath, cmdAuth); err != nil {
			return err
		}

		if l.Bare && !l.Mirror {
			if err := gitc.FetchRefs(repoPath, cmdAuth); err != nil {
				return err
			}
		}

		if !l.Bare && !l.Mirror {
			if err := gitc.TrackRemoteBranches(repoPath); err != nil {
				return err
			}
		}

		if l.LFS && (l.Bare || l.Mirror) {
			sub.Info().
				Msgf("fetching lfs files for %s", types.Green(repo.Name))

			if err := gitc.LFSFetch(repoPath, cmdAuth); err != nil {
				return err
			}
		}

		return nil
	}

	r, err := git.PlainOpen(repoPath)
	if err != nil {
		return err
	}

	// fetch to see if there are any unpullable commits, for example a force push
	err = r.Fetch(&git.FetchOptions{Auth: auth, RemoteName: "origin"})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return err
	}
	sub.Info().
		Msgf("pulling %s", types.Green(repo.Name))
	if !l.Bare && !l.Mirror {
		w, worktreeErr := r.Worktree()
		if worktreeErr != nil && !errors.Is(worktreeErr, git.NoErrAlreadyUpToDate) {
			return worktreeErr
		}
		err = w.Pull(&git.PullOptions{Auth: auth, RemoteName: "origin", SingleBranch: false})
		if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
			return err
		}
	}
	// if everything was ok, fetch everything
	err = r.Fetch(&git.FetchOptions{Auth: auth, RemoteName: "origin", RefSpecs: []config.RefSpec{"+refs/*:refs/*"}})
	if err != nil {
		return err
	}

	return nil
}

// listRemote asks the remote for its refs without fetching anything.
func listRemote(url string, auth transport.AuthMethod) error {
	remoteConfig := config.RemoteConfig{
		Name: "origin",
		URLs: []string{url},
	}

	rem := git.NewRemote(nil, &remoteConfig)

	_, err := rem.List(&git.ListOptions{Auth: auth})

	return err
}

// listRemoteWithGit asks the remote for its refs via `git ls-remote`, avoiding
// go-git's pkt-line parser so SHA-256 and other modern git formats work.
func listRemoteWithGit(gitc gitcmd.GitCmd, url string, auth *gitcmd.Auth) error {
	out, err := gitc.LsRemote(url, auth)
	if err != nil {
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "repository not found") || strings.Contains(lower, "does not appear to be a git repository") {
			return fmt.Errorf("%w: %w", transport.ErrRepositoryNotFound, err)
		}
		return err
	}
	if strings.TrimSpace(out) == "" {
		return transport.ErrEmptyRemoteRepository
	}
	return nil
}

func cloneRepository(repo types.Repo, auth transport.AuthMethod, dry bool, l types.Local, gitc gitcmd.GitCmd, sub zerolog.Logger) error {
	if dry {
		return nil
	}

	useGit := l.LFS || l.GitCMD
	url := repo.URL
	if repo.Origin.SSH {
		url = repo.SSHURL
		if !useGit {
			site := types.Site{}

			err := site.GetValues(url)
			if err != nil {
				return err
			}

			sshAuth, err := goph.Key(repo.Origin.SSHKey, "")
			if err != nil {
				return err
			}

			err = testSSHConnection(site, sshAuth)
			if err != nil {
				return err
			}
		}
	}

	if useGit {
		cmdAuth := repoGitCmdAuth(repo, auth)
		if err := listRemoteWithGit(gitc, url, cmdAuth); err != nil {
			return err
		}

		repoPath := filepath.Join(l.Path, repo.Name)
		if err := gitc.Clone(url, repoPath, l.Bare, l.Mirror, cmdAuth); err != nil {
			return err
		}

		if l.Bare && !l.Mirror {
			if err := gitc.FetchRefs(repoPath, cmdAuth); err != nil {
				return err
			}
		}

		if !l.Bare && !l.Mirror {
			if err := gitc.TrackRemoteBranches(repoPath); err != nil {
				return err
			}
		}

		if l.LFS && (l.Bare || l.Mirror) {
			sub.Info().
				Msgf("fetching lfs files for %s", types.Green(repo.Name))

			if err := gitc.LFSFetch(repoPath, cmdAuth); err != nil {
				return err
			}
		}

		return nil
	}

	err := listRemote(url, auth)
	if err != nil {
		return err
	}

	r := &git.Repository{}
	r, err = git.PlainClone(filepath.Join(l.Path, repo.Name), l.Bare, &git.CloneOptions{
		URL:          url,
		Auth:         auth,
		SingleBranch: false,
		Mirror:       l.Mirror,
	})
	if err != nil {
		return err
	}
	err = r.Fetch(&git.FetchOptions{
		RefSpecs: []config.RefSpec{"refs/*:refs/*"},
		Auth:     auth,
		Force:    true,
	})
	if errors.Is(err, git.NoErrAlreadyUpToDate) {
		err = nil
	}

	return err
}

func testSSHConnection(site types.Site, sshAuth goph.Auth) error {
	client, err := goph.NewConn(&goph.Config{
		User:     site.User,
		Addr:     site.URL,
		Port:     uint(site.Port),
		Auth:     sshAuth,
		Callback: VerifyHost,
	})
	if err == nil && client != nil {
		_ = client.Close()
	}

	return err
}

// VerifyHost TODO.
func VerifyHost(host string, remote net.Addr, key gossh.PublicKey) error {
	// hostFound: is host in known hosts file.
	// err: error if key not in known hosts file
	// OR host in known hosts file but key changed!
	hostFound, err := goph.CheckKnownHost(host, remote, key, "")
	// Host in known hosts but key mismatch!
	// Maybe because of MAN IN THE MIDDLE ATTACK!
	if hostFound && err != nil {
		return err
	}
	// handshake because public key already exists.
	if hostFound && err == nil {
		return nil
	}

	// Add the new host to known hosts file.
	return goph.AddKnownHost(host, remote, key, "")
}

func TempClone(repo types.Repo, tempdir string) (*git.Repository, error) {
	return tempCloneBase(repo, tempdir, false)
}

// TempCloneBare makes a bare clone to upload. Zip files store empty
// directories, so zipped clones stay as Git created them.
func TempCloneBare(repo types.Repo, tempdir string, zipped bool) (*git.Repository, error) {
	r, err := tempCloneBase(repo, tempdir, true)
	if err != nil || zipped {
		return r, err
	}
	return r, gitcmd.GitCmd{CMD: "git"}.KeepRefsDir(tempdir)
}

func TempCloneWithGit(repo types.Repo, tempdir string) error {
	return tempCloneWithGit(repo, tempdir, false)
}

// TempCloneBareWithGit is TempCloneBare with the git command.
func TempCloneBareWithGit(repo types.Repo, tempdir string, zipped bool) error {
	if err := tempCloneWithGit(repo, tempdir, true); err != nil || zipped {
		return err
	}
	return gitcmd.GitCmd{CMD: "git"}.KeepRefsDir(tempdir)
}

func tempCloneWithGit(repo types.Repo, tempdir string, isBare bool) error {
	cloneURL := repo.URL
	var cmdAuth *gitcmd.Auth

	switch {
	case repo.Origin.SSH:
		cloneURL = repo.SSHURL
		if repo.Origin.SSHKey != "" {
			cmdAuth = &gitcmd.Auth{SSHKey: repo.Origin.SSHKey}
		}
	case repo.Token != "":
		cmdAuth = toGitCmdAuth(tokenAuth(repo))
	case repo.Origin.Username != "" && repo.Origin.Password != "":
		cmdAuth = &gitcmd.Auth{
			Username: repo.Origin.Username,
			Password: repo.Origin.Password,
		}
	}

	gitc, err := newGitCmd(repo.Origin.LFS)
	if err != nil {
		return err
	}

	if err := listRemoteWithGit(gitc, cloneURL, cmdAuth); err != nil {
		return err
	}

	if err := gitc.Clone(cloneURL, tempdir, isBare, false, cmdAuth); err != nil {
		return err
	}

	if isBare {
		if err := gitc.FetchRefs(tempdir, cmdAuth); err != nil {
			return err
		}
	} else {
		if err := gitc.Fetch(tempdir, cmdAuth); err != nil {
			return err
		}
		if err := gitc.TrackRemoteBranches(tempdir); err != nil {
			return err
		}
	}

	if repo.Origin.LFS {
		logSub := logger.CreateSubLogger("stage", "tempclone", "url", cloneURL)
		logSub.Info().
			Msgf("fetching lfs files for %s", types.Green(repo.Name))

		if err := gitc.LFSFetch(tempdir, cmdAuth); err != nil {
			return err
		}
	}

	return nil
}

func tempCloneBase(repo types.Repo, tempdir string, isBare bool) (*git.Repository, error) {
	cloneURL := repo.URL
	var auth transport.AuthMethod
	var cmdAuth *gitcmd.Auth

	switch {
	case repo.Origin.SSH:
		cloneURL = repo.SSHURL
		if repo.Origin.SSHKey == "" {
			home := os.Getenv("HOME")
			repo.Origin.SSHKey = path.Join(home, ".ssh", "id_rsa")
		}
		site := types.Site{}
		if err := site.GetValues(cloneURL); err != nil {
			return nil, fmt.Errorf("ssh %s: %w", cloneURL, err)
		}
		sshKey, err := goph.Key(repo.Origin.SSHKey, "")
		if err != nil {
			return nil, fmt.Errorf("ssh %s: %w", cloneURL, err)
		}
		if err := testSSHConnection(site, sshKey); err != nil {
			return nil, fmt.Errorf("ssh %s: %w", cloneURL, err)
		}
		auth, err = ssh.NewPublicKeysFromFile("git", repo.Origin.SSHKey, "")
		if err != nil {
			return nil, fmt.Errorf("ssh %s: %w", cloneURL, err)
		}
		cmdAuth = &gitcmd.Auth{SSHKey: repo.Origin.SSHKey}
	case repo.Token != "":
		auth = tokenAuth(repo)
		cmdAuth = toGitCmdAuth(auth)
	case repo.Origin.Username != "" && repo.Origin.Password != "":
		auth = &http.BasicAuth{
			Username: repo.Origin.Username,
			Password: repo.Origin.Password,
		}
		cmdAuth = toGitCmdAuth(auth)
	}

	logSub := logger.CreateSubLogger("stage", "tempclone", "url", cloneURL)

	if repo.Origin.LFS {
		gitc, err := gitcmd.NewLFS()
		if err != nil {
			return nil, err
		}

		err = gitc.Clone(cloneURL, tempdir, isBare, false, cmdAuth)
		if err != nil {
			return nil, err
		}

		r, err := git.PlainOpen(tempdir)
		if err != nil {
			return nil, err
		}
		err = r.Fetch(&git.FetchOptions{
			RefSpecs: []config.RefSpec{"refs/*:refs/*"},
			Auth:     auth,
			Force:    true,
		})
		if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
			return r, err
		}

		// A regular clone only downloads the LFS objects needed for the
		// checked-out branch. Without fetching the rest, objects referenced
		// by other branches/tags or older commits are missing locally,
		// which makes the later `git push --all` fail with
		// "missing or corrupt local objects".
		logSub.Info().
			Msgf("fetching lfs files for %s", types.Green(repo.Name))

		if lfsErr := gitc.LFSFetch(tempdir, cmdAuth); lfsErr != nil {
			return r, lfsErr
		}

		// Bare backups already contain all refs and LFS objects.
		// Checkout and pull require a working tree and must not run for these clones.
		if isBare {
			return r, nil
		}

		// Get the symbolic reference for HEAD
		headRef, err := r.Head()
		if err != nil {
			return nil, err
		}

		// Retrieve the list of branches
		refs, err := r.Branches()
		if err != nil {
			return nil, err
		}

		// Print the names of branches
		err = refs.ForEach(func(ref *plumbing.Reference) error {
			if ref.Name().Short() != headRef.Name().Short() {
				return gitc.Checkout(tempdir, ref.Name().Short())
			}
			return nil
		})
		if err != nil {
			return nil, err
		}

		err = gitc.Checkout(tempdir, headRef.Name().Short())
		if err != nil {
			return nil, err
		}

		err = gitc.MirrorPull(tempdir, cmdAuth)
		if err != nil {
			return nil, err
		}

		return r, err
	}
	r, err := git.PlainClone(tempdir, isBare, &git.CloneOptions{
		URL:          cloneURL,
		Auth:         auth,
		SingleBranch: false,
	})
	if err != nil {
		return nil, err
	}

	err = r.Fetch(&git.FetchOptions{
		RefSpecs: []config.RefSpec{"refs/*:refs/*"},
		Auth:     auth,
		Force:    true,
	})
	if errors.Is(err, git.NoErrAlreadyUpToDate) {
		return r, nil
	}
	return r, err
}

// CreateRemotePushWithGit pushes a local clone at repoPath to url using only
// the system git CLI (avoiding go-git so SHA-256 and other extensions work).
func CreateRemotePushWithGit(repoPath string, destination types.GenRepo, url, token string, lfs bool) error {
	gitc, err := newGitCmd(lfs)
	if err != nil {
		return err
	}

	remote := RandomString(8)
	if err := gitc.NewRemote(remote, url, repoPath); err != nil {
		return err
	}

	if destination.SSH {
		return gitc.SSHPushWithOptions(repoPath, remote, destination.SSHKey, destination.Force)
	}

	var cmdAuth *gitcmd.Auth
	if token != "" {
		cmdAuth = &gitcmd.Auth{
			Username: "xyz",
			Password: token,
		}
	}

	return gitc.PushWithOptions(repoPath, remote, destination.Force, cmdAuth)
}

// CreateRemotePush pushes to url using the caller's resolved token or SSH configuration.
func CreateRemotePush(repo *git.Repository, destination types.GenRepo, url, token string, lfs bool) error {
	var auth transport.AuthMethod
	if destination.SSH {
		if destination.SSHKey == "" {
			home := os.Getenv("HOME")
			destination.SSHKey = path.Join(home, ".ssh", "id_rsa")
		}
		site := types.Site{}

		err := site.GetValues(url)
		if err != nil {
			return fmt.Errorf("ssh %s: %w", url, err)
		}

		sshAuth, err := goph.Key(destination.SSHKey, "")
		if err != nil {
			return fmt.Errorf("ssh %s: %w", url, err)
		}

		err = testSSHConnection(site, sshAuth)
		if err != nil {
			return fmt.Errorf("ssh %s: %w", url, err)
		}

		auth, err = ssh.NewPublicKeysFromFile("git", destination.SSHKey, "")
		if err != nil {
			return fmt.Errorf("ssh %s: %w", url, err)
		}
	} else {
		auth = &http.BasicAuth{
			Username: "xyz",
			Password: token,
		}
	}
	if lfs {
		gitc, err := gitcmd.NewLFS()
		if err != nil {
			return err
		}
		worktree, err := repo.Worktree()
		if err != nil {
			return err
		}

		remote := RandomString(8)

		if destination.SSH {
			err = gitc.NewRemote(remote, url, worktree.Filesystem.Root())
			if err != nil {
				return err
			}

			err = gitc.SSHPushWithOptions(worktree.Filesystem.Root(), remote, destination.SSHKey, destination.Force)
			if err != nil {
				return err
			}
		} else {
			err = gitc.NewRemote(remote, url, worktree.Filesystem.Root())
			if err != nil {
				return err
			}

			err = gitc.PushWithOptions(worktree.Filesystem.Root(), remote, destination.Force, toGitCmdAuth(auth))
			if err != nil {
				return err
			}
		}

		return nil
	}
	remoteconfig := config.RemoteConfig{Name: RandomString(8), URLs: []string{url}}
	remote, err := repo.CreateRemote(&remoteconfig)
	if err != nil {
		return err
	}

	headref, err := repo.Head()
	if err != nil {
		return err
	}

	pushoptions := git.PushOptions{Force: destination.Force, Auth: auth, RemoteName: remote.Config().Name, RefSpecs: []config.RefSpec{config.RefSpec(fmt.Sprintf("%s:%s", headref.Name(), headref.Name()))}}

	err = repo.Push(&pushoptions)
	if err == nil || errors.Is(err, git.NoErrAlreadyUpToDate) {
		refspecs, err := getPushRefSpecs(repo, headref.Name())
		if err != nil {
			return err
		}

		var pushErrors []error
		// Keep valid refs moving when a destination hook rejects one branch or tag.
		for _, refspec := range refspecs {
			pushoptions.RefSpecs = []config.RefSpec{refspec}
			err = repo.Push(&pushoptions)
			if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
				pushErrors = append(pushErrors, err)
			}
		}

		return errors.Join(pushErrors...)
	}
	return err
}

func getPushRefSpecs(repo *git.Repository, skip plumbing.ReferenceName) ([]config.RefSpec, error) {
	refs, err := repo.References()
	if err != nil {
		return nil, err
	}

	refspecs := []config.RefSpec{}
	err = refs.ForEach(func(ref *plumbing.Reference) error {
		name := ref.Name()
		if name == skip || (!name.IsBranch() && !name.IsTag()) {
			return nil
		}

		refspecs = append(refspecs, config.RefSpec(fmt.Sprintf("%s:%s", name, name)))
		return nil
	})
	return refspecs, err
}

func RandomString(length int) string {
	charset := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

	b := make([]byte, length)
	for i := range b {
		b[i] = charset[rand.IntN(len(charset))]
	}
	return string(b)
}
