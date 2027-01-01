package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/bradleyfalzon/ghinstallation/v2"
	"github.com/cooperspencer/gickup/logger"
	"github.com/cooperspencer/gickup/types"
	"github.com/google/go-github/v74/github"
	"github.com/rs/zerolog"
	"github.com/shurcooL/githubv4"
	"golang.org/x/oauth2"
)

type Repository struct {
	Name  string
	Owner struct {
		Login string
	}
}

type User struct {
	Login                     string
	RepositoriesContributedTo struct {
		Nodes    []Repository
		PageInfo struct {
			EndCursor   githubv4.String
			HasNextPage bool
		}
	} `graphql:"repositoriesContributedTo(contributionTypes: [COMMIT, PULL_REQUEST, REPOSITORY], first: 100, after: $reposCursor)"`
}

type Query struct {
	User User `graphql:"user(login: $userLogin)"`
}

type V4Repo struct {
	User       string
	Repository string
}

// githubInstanceURL returns the canonical base URL for a GitHub instance.
// Defaults to "https://github.com" if rawURL is empty.
func githubInstanceURL(rawURL string) string {
	if rawURL == "" {
		return "https://github.com"
	}
	return strings.TrimRight(rawURL, "/")
}

// isGHE returns true when the URL refers to a GitHub Enterprise Server instance.
func isGHE(instanceURL string) bool {
	u := strings.TrimPrefix(instanceURL, "https://")
	u = strings.TrimPrefix(u, "http://")
	return !strings.HasPrefix(u, "github.com")
}

// hosterFromURL extracts the hostname portion from a GitHub instance URL.
func hosterFromURL(instanceURL string) string {
	u := strings.TrimPrefix(instanceURL, "https://")
	u = strings.TrimPrefix(u, "http://")
	if idx := strings.Index(u, "/"); idx != -1 {
		return u[:idx]
	}
	return u
}

// newGithubClient creates an authenticated GitHub client.
// When App authentication fields are configured it uses a GitHub App installation token;
// otherwise it falls back to a personal access token or an unauthenticated client.
// It returns the client, the access token string (for git operations), and any error.
func newGithubClient(ctx context.Context, repo types.GenRepo) (*github.Client, string, error) {
	instURL := githubInstanceURL(repo.URL)

	if repo.HasAppAuth() {
		itr, err := ghinstallation.NewKeyFromFile(http.DefaultTransport, repo.AppID, repo.AppInstallationID, repo.AppPrivateKeyFile)
		if err != nil {
			return nil, "", fmt.Errorf("github app auth: %w", err)
		}
		var client *github.Client
		if isGHE(instURL) {
			apiBase := instURL + "/api/v3/"
			uploadURL := instURL + "/uploads/"
			itr.BaseURL = apiBase
			client, err = github.NewEnterpriseClient(apiBase, uploadURL, &http.Client{Transport: itr})
			if err != nil {
				return nil, "", fmt.Errorf("github enterprise client: %w", err)
			}
		} else {
			client = github.NewClient(&http.Client{Transport: itr})
		}
		token, err := itr.Token(ctx)
		if err != nil {
			return nil, "", fmt.Errorf("github app token: %w", err)
		}
		return client, token, nil
	}

	token := repo.GetToken()

	var tc *http.Client
	if token != "" {
		ts := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token})
		tc = oauth2.NewClient(ctx, ts)
	}

	if isGHE(instURL) {
		apiBase := instURL + "/api/v3/"
		uploadURL := instURL + "/uploads/"
		client, err := github.NewEnterpriseClient(apiBase, uploadURL, tc)
		if err != nil {
			return nil, "", fmt.Errorf("github enterprise client: %w", err)
		}
		return client, token, nil
	}

	if token == "" {
		return github.NewClient(nil), "", nil
	}

	return github.NewClient(tc), token, nil
}

func getv4(token, user, instanceURL string, sub zerolog.Logger) []V4Repo {
	repos := []V4Repo{}
	tokenSource := oauth2.StaticTokenSource(
		&oauth2.Token{AccessToken: token},
	)
	oauth2Client := oauth2.NewClient(context.Background(), tokenSource)

	var client *githubv4.Client
	if isGHE(instanceURL) {
		graphqlURL := instanceURL + "/api/graphql"
		client = githubv4.NewEnterpriseClient(graphqlURL, oauth2Client)
	} else {
		client = githubv4.NewClient(oauth2Client)
	}

	var query Query
	variables := map[string]interface{}{
		"userLogin":   githubv4.String(user), // Replace with the username you want to retrieve contributed projects from
		"reposCursor": (*githubv4.String)(nil),
	}
	for {
		err := client.Query(context.Background(), &query, variables)
		if err != nil {
			sub.Error().
				Msg(err.Error())
			return []V4Repo{}
		}

		projects := query.User.RepositoriesContributedTo.Nodes
		for _, project := range projects {
			repos = append(repos, V4Repo{User: project.Owner.Login, Repository: project.Name})
		}

		if !query.User.RepositoriesContributedTo.PageInfo.HasNextPage {
			break
		}
		variables["reposCursor"] = githubv4.NewString(query.User.RepositoriesContributedTo.PageInfo.EndCursor)
	}
	return repos
}

func addWiki(r github.Repository, repo types.GenRepo, token, hoster string, useGit bool) types.Repo {
	if !(r.GetHasWiki() && repo.Wiki &&
		types.StatRemoteWithGit(r.GetCloneURL(), r.GetSSHURL(), token, repo, useGit)) {
		return types.Repo{}
	}

	return types.Repo{
		Name:        r.GetName() + ".wiki",
		URL:         types.DotGitRx.ReplaceAllString(r.GetCloneURL(), ".wiki.git"),
		SSHURL:      types.DotGitRx.ReplaceAllString(r.GetSSHURL(), ".wiki.git"),
		Token:       token,
		Origin:      repo,
		Owner:       r.GetOwner().GetLogin(),
		Hoster:      hoster,
		Description: r.GetDescription(),
		Private:     r.GetPrivate(),
		NoTokenUser: true,
	}
}

// Get TODO.
func Get(conf *types.Conf) ([]types.Repo, bool) {
	ran := false
	repos := []types.Repo{}
	for _, repo := range conf.Source.Github {
		instURL := githubInstanceURL(repo.URL)
		hoster := hosterFromURL(instURL)
		sub := logger.CreateSubLogger("stage", "github", "url", instURL)
		err := repo.Filter.ParseDuration()
		if err != nil {
			sub.Warn().
				Msg(err.Error())
		}
		ran = true
		if repo.User == "" {
			sub.Info().
				Msg("grabbing my repositories")
		} else {
			sub.Info().
				Msgf("grabbing the repositories from %s", repo.User)
		}

		opt := &github.RepositoryListOptions{
			ListOptions: github.ListOptions{
				PerPage: 50,
			},
		}

		i := 1
		githubrepos := []*github.Repository{}

		client, token, err := newGithubClient(context.TODO(), repo)
		if err != nil {
			sub.Error().Msg(err.Error())
			continue
		}

		v4user := repo.User
		if token != "" && !repo.HasAppAuth() {
			user, _, err := client.Users.Get(context.TODO(), "")
			if err != nil {
				sub.Error().
					Msg(err.Error())
				continue
			}

			if repo.User == "" || repo.User == user.GetLogin() {
				repo.User = ""
				v4user = user.GetLogin()
			}
		}

		if token != "" && v4user != "" && repo.Contributed {
			if repo.HasAppAuth() {
				sub.Warn().Msg("contributed repos are not supported with GitHub App authentication, skipping")
			} else {
				for _, r := range getv4(token, v4user, instURL, sub) {
					githubRepo, _, err := client.Repositories.Get(context.Background(), r.User, r.Repository)
					if err != nil {
						sub.Error().
							Msg(err.Error())
						continue
					}
					githubrepos = append(githubrepos, githubRepo)
				}
			}
		}

		for {
			opt.Page = i
			var fetchedRepos []*github.Repository
			var status *github.Response
			var err error

			if repo.HasAppAuth() {
				appListOpt := &github.ListOptions{Page: i, PerPage: opt.PerPage}
				var result *github.ListRepositories
				result, status, err = client.Apps.ListRepos(context.TODO(), appListOpt)
				if result != nil {
					fetchedRepos = result.Repositories
				}
			} else {
				fetchedRepos, status, err = client.Repositories.List(context.TODO(), repo.User, opt)
			}

			if err != nil {
				sub.Error().
					Msg(err.Error())
				var rateLimitErr *github.RateLimitError
				var abuseRateLimitErr *github.AbuseRateLimitError
				if errors.As(err, &rateLimitErr) {
					sub.Warn().Msg("wait for one hour.")
					time.Sleep(1 * time.Hour)
					continue
				}
				if errors.As(err, &abuseRateLimitErr) {
					sub.Warn().Msg("wait for one hour.")
					time.Sleep(1 * time.Hour)
					continue
				}

				if status != nil && status.StatusCode == http.StatusNotFound {
					break
				}
				break
			}
			if len(fetchedRepos) == 0 {
				break
			}
			githubrepos = append(githubrepos, fetchedRepos...)
			i++
		}

		if repo.Starred {
			i = 1
			opt := &github.ActivityListStarredOptions{
				ListOptions: github.ListOptions{
					PerPage: 50,
				},
			}

			for {
				opt.ListOptions.Page = i
				repos, _, err := client.Activity.ListStarred(context.TODO(), repo.User, opt)
				if err != nil {
					sub.Error().
						Msg(err.Error())
				}
				if len(repos) == 0 {
					break
				}
				for _, starredrepo := range repos {
					githubrepos = append(githubrepos, starredrepo.Repository)
				}
				i++
			}
		}

		include := types.GetMap(repo.Include)
		includeorgs := types.GetMap(repo.IncludeOrgs)
		exclude := types.GetMap(repo.Exclude)
		excludeorgs := types.GetMap(repo.ExcludeOrgs)
		for i := range repo.Filter.Languages {
			repo.Filter.Languages[i] = strings.ToLower(repo.Filter.Languages[i])
		}
		languages := types.GetMap(repo.Filter.Languages)

		seen := map[string]bool{}
		for _, r := range githubrepos {
			repoKey := strings.ToLower(r.GetOwner().GetLogin() + "/" + r.GetName())
			if seen[repoKey] {
				continue
			}
			seen[repoKey] = true

			sub.Debug().Msg(r.GetCloneURL())
			if repo.Filter.ExcludeForks {
				if r.GetFork() {
					continue
				}
			}
			if repo.Filter.ExcludeArchived {
				if r.GetArchived() {
					continue
				}
			}
			if len(repo.Filter.Languages) > 0 {
				if r.Language == nil || !languages[strings.ToLower(*r.Language)] {
					continue
				}
			}
			if r.GetStargazersCount() < repo.Filter.Stars {
				continue
			}
			if repo.Filter.LastActivityDuration != 0 {
				if r.PushedAt == nil || time.Since(r.PushedAt.Time) > repo.Filter.LastActivityDuration {
					continue
				}
			}

			if exclude[r.GetName()] {
				continue
			}

			if excludeorgs[r.GetOwner().GetLogin()] {
				continue
			}

			if include[r.GetName()] {
				repos = append(repos, types.Repo{
					Name:        r.GetName(),
					URL:         r.GetCloneURL(),
					SSHURL:      r.GetSSHURL(),
					Token:       token,
					Origin:      repo,
					Owner:       r.GetOwner().GetLogin(),
					Hoster:      hoster,
					Description: r.GetDescription(),
					Private:     r.GetPrivate(),
					Issues:      GetIssues(r, client, repo),
					NoTokenUser: true,
				})
				wiki := addWiki(*r, repo, token, hoster, conf.GitCMD)
				if wiki.Name != "" {
					repos = append(repos, wiki)
				}

				continue
			}

			if len(repo.Include) == 0 {
				if len(includeorgs) > 0 {
					if includeorgs[r.GetOwner().GetLogin()] {
						repos = append(repos, types.Repo{
							Name:        r.GetName(),
							URL:         r.GetCloneURL(),
							SSHURL:      r.GetSSHURL(),
							Token:       token,
							Origin:      repo,
							Owner:       r.GetOwner().GetLogin(),
							Hoster:      hoster,
							Description: r.GetDescription(),
							Private:     r.GetPrivate(),
							Issues:      GetIssues(r, client, repo),
							NoTokenUser: true,
						})
						wiki := addWiki(*r, repo, token, hoster, conf.GitCMD)
						if wiki.Name != "" {
							repos = append(repos, wiki)
						}
					}
				} else {
					repos = append(repos, types.Repo{
						Name:        r.GetName(),
						URL:         r.GetCloneURL(),
						SSHURL:      r.GetSSHURL(),
						Token:       token,
						Origin:      repo,
						Owner:       r.GetOwner().GetLogin(),
						Hoster:      hoster,
						Description: r.GetDescription(),
						Private:     r.GetPrivate(),
						Issues:      GetIssues(r, client, repo),
						NoTokenUser: true,
					})
					wiki := addWiki(*r, repo, token, hoster, conf.GitCMD)
					if wiki.Name != "" {
						repos = append(repos, wiki)
					}
				}
			}
		}
		if repo.Gists {
			gistlistoptions := &github.GistListOptions{ListOptions: github.ListOptions{PerPage: 50}}
			i := 1
			errorcount := 0
			for {
				gistlistoptions.Page = i
				gists, _, err := client.Gists.List(context.Background(), repo.User, gistlistoptions)
				if err != nil {
					sub.Error().
						Msg(err.Error())
					var rateLimitErr *github.RateLimitError
					var abuseRateLimitErr *github.AbuseRateLimitError
					if errors.As(err, &rateLimitErr) || errors.As(err, &abuseRateLimitErr) {
						sub.Warn().Msg("wait for one hour.")
						time.Sleep(1 * time.Hour)
						continue
					}
					if errorcount < 5 {
						errorcount++
						time.Sleep(5 * time.Second)
						continue
					}
					break
				}
				errorcount = 0
				if len(gists) == 0 {
					break
				}

				for _, gist := range gists {
					sub.Debug().Msg(gist.GetHTMLURL())
					gistSSHURL := fmt.Sprintf("git@gist.github.com:%s.git", gist.GetID())
					if isGHE(instURL) {
						gistSSHURL = fmt.Sprintf("git@%s:gist/%s.git", hoster, gist.GetID())
					}
					repos = append(repos, types.Repo{
						Name:        fmt.Sprintf("gists%c%s", os.PathSeparator, gist.GetID()),
						URL:         gist.GetHTMLURL(),
						SSHURL:      gistSSHURL,
						Token:       token,
						Origin:      repo,
						Owner:       gist.GetOwner().GetLogin(),
						Hoster:      hoster,
						Description: gist.GetDescription(),
						Private:     !gist.GetPublic(),
						NoTokenUser: true,
					})
				}

				i++
			}
		}
	}

	return repos, ran
}

// GetOrCreate returns the destination's clone URL and resolved push token,
// creating the repository if needed.
func GetOrCreate(destination types.GenRepo, repo types.Repo) (string, string, error) {
	client, token, err := newGithubClient(context.TODO(), destination)
	if err != nil {
		return "", "", err
	}

	dest := types.GithubDestination{}
	login := ""
	if destination.Organization == "" {
		user, _, err := client.Users.Get(context.TODO(), "")
		if err != nil {
			return "", "", err
		}
		dest.User = user
		login = user.GetLogin()
	} else {
		organization, _, err := client.Organizations.Get(context.TODO(), destination.Organization)
		if err != nil {
			return "", "", err
		}
		dest.Organization = organization
		login = organization.GetLogin()
	}

	r, _, err := client.Repositories.Get(context.TODO(), login, repo.Name)
	if err != nil {
		if !strings.Contains(err.Error(), "404 Not Found") {
			return "", "", err
		}
		if destination.Visibility.Repositories == "" {
			destination.Visibility.Repositories = "private"
		}
		if destination.Organization == "" {
			r, _, err = client.Repositories.Create(context.TODO(), "", &github.Repository{Name: github.String(repo.Name), Private: github.Bool(destination.Visibility.Repositories == "private"), Visibility: github.String(destination.Visibility.Repositories), Owner: dest.User})
			if err != nil {
				return "", "", err
			}
		} else {
			r, _, err = client.Repositories.Create(context.TODO(), dest.Organization.GetLogin(), &github.Repository{Name: github.String(repo.Name), Private: github.Bool(destination.Visibility.Repositories == "private"), Visibility: github.String(destination.Visibility.Repositories), Organization: dest.Organization})
			if err != nil {
				return "", "", err
			}
		}
	}

	if destination.SSH {
		return r.GetSSHURL(), token, nil
	}

	return r.GetCloneURL(), token, nil
}

// GetIssues get issues
func GetIssues(repo *github.Repository, client *github.Client, conf types.GenRepo) map[string]interface{} {
	sub := logger.CreateSubLogger("stage", "github", "url", githubInstanceURL(conf.URL))
	issues := map[string]interface{}{}
	if conf.Issues {
		listOptions := &github.IssueListByRepoOptions{State: "all", ListCursorOptions: github.ListCursorOptions{PerPage: 100}}
		errorcount := 0
		for {
			i, response, err := client.Issues.ListByRepo(context.Background(), repo.GetOwner().GetLogin(), repo.GetName(), listOptions)
			if err != nil {
				if response != nil && response.StatusCode == http.StatusForbidden {
					sub.Error().Err(err).Str("repo", repo.GetName()).Msg("can't fetch issues")
					return issues
				}
				if errorcount < 5 {
					sub.Warn().Err(err).Str("repo", repo.GetName()).Msg("can't fetch issues")
					time.Sleep(5 * time.Second)
					errorcount++
				} else {
					sub.Error().Err(err).Str("repo", repo.GetName()).Msg("giving up on fetching issues")
					return issues
				}
			} else {
				for _, issue := range i {
					issues[strconv.Itoa(issue.GetNumber())] = issue
				}

				if response.After == "" {
					break
				}

				listOptions.After = response.After
			}
		}
	}
	return issues
}
