package bitbucket

import (
	"net/url"
	"strings"
	"time"

	"github.com/cooperspencer/gickup/logger"
	"github.com/cooperspencer/gickup/types"
	"github.com/ktrysmt/go-bitbucket"
	"github.com/rs/zerolog"
)

var sub zerolog.Logger

func extractCloneURLs(links map[string]interface{}) (string, string) {
	cloneLinks, _ := links["clone"].([]interface{})
	var httpURL, sshURL string
	for _, raw := range cloneLinks {
		link, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		href, ok := link["href"].(string)
		if !ok || href == "" {
			continue
		}
		name, _ := link["name"].(string)
		switch strings.ToLower(name) {
		case "https", "http":
			if httpURL == "" {
				httpURL = href
			}
		case "ssh":
			if sshURL == "" {
				sshURL = href
			}
		default:
			if strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://") {
				if httpURL == "" {
					httpURL = href
				}
			} else if sshURL == "" {
				sshURL = href
			}
		}
	}
	return httpURL, sshURL
}

// Get TODO.
func Get(conf *types.Conf) ([]types.Repo, bool) {
	ran := false
	repos := []types.Repo{}
	for _, repo := range conf.Source.BitBucket {
		ran = true
		repo.Token = repo.GetToken()
		if repo.Token != "" && repo.Password == "" {
			repo.Password = repo.Token
		}
		if repo.User == "" {
			repo.User = repo.Username
		}

		if repo.Username == "" && repo.User != "" {
			repo.Username = repo.User
		}

		include := types.GetMap(repo.Include)
		exclude := types.GetMap(repo.Exclude)
		includeorgs := types.GetMap(repo.IncludeOrgs)
		excludeorgs := types.GetMap(repo.ExcludeOrgs)

		if repo.URL == "" {
			repo.URL = bitbucket.DEFAULT_BITBUCKET_API_BASE_URL
		}
		sub = logger.CreateSubLogger("stage", "bitbucket", "url", repo.URL)

		client, err := bitbucket.NewBasicAuth(repo.Email, repo.Password)
		if err != nil {
			sub.Error().Err(err).Msg("issues creating basic auth")
			continue
		}

		if repo.URL != bitbucket.DEFAULT_BITBUCKET_API_BASE_URL {
			bitbucketURL, err := url.Parse(repo.URL)
			if err != nil {
				sub.Error().
					Msg(err.Error())
				continue
			}
			client.SetApiBaseURL(*bitbucketURL)
		}

		err = repo.Filter.ParseDuration()
		if err != nil {
			sub.Warn().
				Msg(err.Error())
		}

		sub.Info().
			Msgf("grabbing repositories from %s", repo.User)

		repoRes, err := client.Repositories.ListForAccount(&bitbucket.RepositoriesOptions{Owner: repo.Organization})
		var repositories []bitbucket.Repository
		if err == nil {
			repositories = repoRes.Items
			workspaces, err := client.Workspaces.List()
			if err != nil {
				sub.Error().
					Msg(err.Error())
			} else {
				for _, workspace := range workspaces.Workspaces {
					if workspace.Slug != repo.User {
						if len(includeorgs) > 0 {
							if !includeorgs[workspace.Slug] {
								continue
							}
						}
						if len(excludeorgs) > 0 {
							if excludeorgs[workspace.Slug] {
								continue
							}
						}
						workspacerepos, err := client.Repositories.ListForAccount(&bitbucket.RepositoriesOptions{Owner: workspace.Slug})
						if err != nil {
							sub.Error().
								Msg(err.Error())
						} else {
							repositories = append(repositories, workspacerepos.Items...)
						}
					}
				}
			}
		} else {
			sub.Error().Msgf("error fetching Bitbucket workspace repositories: %s", err.Error())
			continue
		}

		for _, r := range repositories {
			httpURL, sshURL := extractCloneURLs(r.Links)
			if httpURL != "" {
				sub.Debug().Msg(httpURL)
			} else if sshURL != "" {
				sub.Debug().Msg(sshURL)
			}
			user := repo.User
			if r.Owner != nil {
				if _, ok := r.Owner["username"]; ok {
					if v, ok2 := r.Owner["username"].(string); ok2 {
						user = v
					}
				} else {
					if _, ok := r.Owner["nickname"]; ok {
						if v, ok2 := r.Owner["nickname"].(string); ok2 {
							user = v
						}
					}
				}
			}

			if r.UpdatedOnTime != nil && time.Since(*r.UpdatedOnTime) > repo.Filter.LastActivityDuration && repo.Filter.LastActivityDuration != 0 {
				continue
			}

			if exclude[r.Name] {
				continue
			}

			origin := repo
			if repo.Username != "" {
				origin.User = repo.Username
			}

			if include[r.Name] {
				repos = append(repos, types.Repo{
					Name:        r.Name,
					URL:         httpURL,
					SSHURL:      sshURL,
					Token:       repo.Token,
					Origin:      origin,
					Owner:       user,
					Hoster:      types.GetHost(repo.URL),
					Description: r.Description,
					Private:     r.Is_private,
				})

				continue
			}

			if len(include) == 0 {
				repos = append(repos, types.Repo{
					Name:        r.Name,
					URL:         httpURL,
					SSHURL:      sshURL,
					Token:       repo.Token,
					Origin:      origin,
					Owner:       user,
					Hoster:      types.GetHost(repo.URL),
					Description: r.Description,
					Private:     r.Is_private,
				})
			}
		}
	}

	return repos, ran
}
