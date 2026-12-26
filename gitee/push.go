package gitee

import (
	"errors"
	"fmt"

	"github.com/cooperspencer/gickup/gitcmd"
	"github.com/cooperspencer/gickup/local"
	"github.com/cooperspencer/gickup/types"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport/http"
)

// PushHTTPS pushes to a Gitee HTTPS remote. Gitee requires the token owner's
// login as the Git username.
func PushHTTPS(repo *git.Repository, repoPath string, destination types.GenRepo, url, login, token string, lfs, useGit bool) error {
	auth := &gitcmd.Auth{Username: login, Password: token}
	if useGit {
		gitc, err := newGitCmd(lfs)
		if err != nil {
			return err
		}
		remote := local.RandomString(8)
		if err := gitc.NewRemote(remote, url, repoPath); err != nil {
			return err
		}
		return gitc.PushWithOptions(repoPath, remote, destination.Force, auth)
	}

	httpAuth := &http.BasicAuth{Username: login, Password: token}
	if lfs {
		gitc, err := gitcmd.NewLFS()
		if err != nil {
			return err
		}
		worktree, err := repo.Worktree()
		if err != nil {
			return err
		}
		remote := local.RandomString(8)
		if err := gitc.NewRemote(remote, url, worktree.Filesystem.Root()); err != nil {
			return err
		}
		return gitc.PushWithOptions(worktree.Filesystem.Root(), remote, destination.Force, auth)
	}

	remoteconfig := config.RemoteConfig{Name: local.RandomString(8), URLs: []string{url}}
	remote, err := repo.CreateRemote(&remoteconfig)
	if err != nil {
		return err
	}

	headref, err := repo.Head()
	if err != nil {
		return err
	}

	pushoptions := git.PushOptions{Force: destination.Force, Auth: httpAuth, RemoteName: remote.Config().Name, RefSpecs: []config.RefSpec{config.RefSpec(fmt.Sprintf("%s:%s", headref.Name(), headref.Name()))}}
	err = repo.Push(&pushoptions)
	if err == nil || errors.Is(err, git.NoErrAlreadyUpToDate) {
		refspecs, err := pushRefSpecs(repo, headref.Name())
		if err != nil {
			return err
		}

		var pushErrors []error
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

func newGitCmd(lfs bool) (gitcmd.GitCmd, error) {
	if lfs {
		return gitcmd.NewLFS()
	}
	return gitcmd.New()
}

func pushRefSpecs(repo *git.Repository, skip plumbing.ReferenceName) ([]config.RefSpec, error) {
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
