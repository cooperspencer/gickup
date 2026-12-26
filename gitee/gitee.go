package gitee

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cooperspencer/gickup/logger"
	"github.com/cooperspencer/gickup/types"
)

const DefaultURL = "https://gitee.com"

var errNotFound = errors.New("repository not found")

var httpClient = &http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type client struct {
	baseURL string
	token   string
}

type project struct {
	FullName    string    `json:"full_name"`
	Description string    `json:"description"`
	Private     bool      `json:"private"`
	Internal    bool      `json:"internal"`
	Fork        bool      `json:"fork"`
	Status      string    `json:"status"`
	Language    string    `json:"language"`
	Stars       int       `json:"stargazers_count"`
	Pushed      time.Time `json:"pushed_at"`
	HasIssues   bool      `json:"has_issues"`
	HasWiki     bool      `json:"has_wiki"`
}

func newClient(baseURL, token string) client {
	if baseURL == "" {
		baseURL = DefaultURL
	}
	return client{baseURL: strings.TrimSuffix(strings.TrimRight(baseURL, "/"), "/api/v5"), token: token}
}

func (c client) request(method, endpoint string, params url.Values, result any) (http.Header, error) {
	address := c.baseURL + "/api/v5" + endpoint
	var body io.Reader
	if method == http.MethodPost || method == http.MethodPatch {
		params.Set("access_token", c.token)
		body = strings.NewReader(params.Encode())
	} else if len(params) > 0 {
		address += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(context.Background(), method, address, body)
	if err != nil {
		return nil, err
	}
	if method == http.MethodPost || method == http.MethodPatch {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		if e, ok := errors.AsType[*url.Error](err); ok {
			err = e.Err
		}
		return nil, fmt.Errorf("%s %s: %w", method, endpoint, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var detail struct {
			Message string `json:"message"`
		}
		message := resp.Status
		if json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&detail) == nil && detail.Message != "" {
			message += ": " + detail.Message
			if c.token != "" {
				message = strings.NewReplacer(c.token, "[redacted]", url.QueryEscape(c.token), "[redacted]").Replace(message)
			}
		}
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%s %s: %s: %w", method, endpoint, message, errNotFound)
		}
		return nil, fmt.Errorf("%s %s: %s", method, endpoint, message)
	}
	if result == nil {
		return resp.Header, nil
	}
	if err := json.NewDecoder(resp.Body).Decode(result); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s %s: %w", method, endpoint, err)
	}
	return resp.Header, nil
}

func (c client) deleteRepo(fullName string) error {
	_, err := c.request(http.MethodDelete, "/repos/"+fullName, nil, nil)
	if errors.Is(err, errNotFound) {
		return nil
	}
	return err
}

func list[T any](c client, endpoint string, params url.Values) ([]T, error) {
	const pageSize = 100
	params.Set("per_page", strconv.Itoa(pageSize))
	var items []T
	for page := 1; ; page++ {
		params.Set("page", strconv.Itoa(page))
		var batch []T
		headers, err := c.request(http.MethodGet, endpoint, params, &batch)
		if err != nil {
			return items, fmt.Errorf("page %d: %w", page, err)
		}
		if batch == nil {
			return items, fmt.Errorf("%s: missing list on page %d", endpoint, page)
		}
		items = append(items, batch...)
		if total := headers.Get("Total_page"); total != "" {
			pages, err := strconv.Atoi(total)
			if err != nil || pages < 0 || page < pages && len(batch) == 0 {
				return items, fmt.Errorf("%s: inconsistent pagination on page %d", endpoint, page)
			}
			if page >= pages {
				return items, nil
			}
		} else if len(batch) < pageSize {
			return items, nil
		}
	}
}

func (c client) login() (string, error) {
	var user struct {
		Login string `json:"login"`
	}
	if _, err := c.request(http.MethodGet, "/user", nil, &user); err != nil {
		return "", err
	}
	if user.Login == "" {
		return "", errors.New("missing gitee login")
	}
	return user.Login, nil
}

func validPath(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, `/\?#`)
}

func (c client) cloneURLs(fullName string) (string, string) {
	return c.baseURL + "/" + fullName + ".git", "git@" + types.GetHost(c.baseURL) + ":" + fullName + ".git"
}

func (p project) matches(f types.Filter) bool {
	if f.ExcludeArchived {
		switch strings.ToLower(strings.TrimSpace(p.Status)) {
		case "暂停", "已暂停", "关闭", "已关闭", "归档", "已归档", "paused", "closed", "archived": //nolint:gosmopolitan // Gitee archive status values are Chinese.
			return false
		}
	}
	if f.ExcludeForks && p.Fork {
		return false
	}
	if p.Stars < f.Stars || f.LastActivityDuration != 0 && (p.Pushed.IsZero() || time.Since(p.Pushed) > f.LastActivityDuration) {
		return false
	}
	return len(f.Languages) == 0 || slices.ContainsFunc(f.Languages, func(lang string) bool {
		return strings.EqualFold(lang, p.Language)
	})
}

func getRepoVisibility(visibility string, private bool) bool {
	switch visibility {
	case "public":
		return false
	case "private":
		return true
	default:
		return private
	}
}

func (c client) issues(fullName string) (map[string]interface{}, error) {
	items, err := list[json.RawMessage](c, "/repos/"+fullName+"/issues", url.Values{"state": {"all"}})
	issues := make(map[string]interface{}, len(items))
	for _, item := range items {
		var issue struct {
			Number string `json:"number"`
		}
		if json.Unmarshal(item, &issue) != nil || !validPath(issue.Number) {
			return issues, fmt.Errorf("%s: invalid issue number", fullName)
		}
		issues[issue.Number] = item
	}
	return issues, err
}

// Get discovers personal and organization repositories on Gitee.
func Get(conf *types.Conf) ([]types.Repo, bool) {
	ran := false
	repos := []types.Repo{}
	for _, repo := range conf.Source.Gitee {
		ran = true
		c := newClient(repo.URL, repo.GetToken())
		repo.URL = c.baseURL
		sub := logger.CreateSubLogger("stage", "gitee", "url", repo.URL)
		if err := repo.Filter.ParseDuration(); err != nil {
			sub.Warn().
				Msg(err.Error())
		}
		var err error
		login := ""
		if c.token != "" {
			login, err = c.login()
			if err != nil {
				sub.Error().
					Msg(err.Error())
				continue
			}
		}
		selectedUser := repo.User
		if selectedUser == "" {
			sub.Info().
				Msg("grabbing my repositories")
		} else {
			sub.Info().
				Msgf("grabbing repositories from %s", selectedUser)
		}
		orgs := slices.Clone(repo.IncludeOrgs)
		if repo.Organization != "" {
			orgs = append(orgs, repo.Organization)
		}
		var projects []project
		self := c.token != "" && (selectedUser == "" || strings.EqualFold(selectedUser, login))
		switch {
		case self && (selectedUser != "" || repo.Organization == ""):
			affiliation := "owner,collaborator,organization_member"
			if len(orgs) > 0 {
				affiliation = "owner,collaborator"
			}
			projects, err = list[project](c, "/user/repos", url.Values{"affiliation": {affiliation}})
		case selectedUser != "":
			projects, err = list[project](c, "/users/"+url.PathEscape(selectedUser)+"/repos", url.Values{"type": {"personal"}})
		case len(orgs) == 0:
			sub.Error().
				Msg("Gitee requires a token, user or organization")
			continue
		}
		if err != nil {
			sub.Error().
				Msg(err.Error())
		}
		for _, org := range orgs {
			if slices.Contains(repo.ExcludeOrgs, org) {
				continue
			}
			items, err := list[project](c, "/orgs/"+url.PathEscape(org)+"/repos", url.Values{})
			if err != nil {
				sub.Error().
					Msg(err.Error())
			}
			projects = append(projects, items...)
		}
		include, exclude := types.GetMap(repo.Include), types.GetMap(repo.Exclude)
		seen := map[string]bool{}
		for _, p := range projects {
			owner, name, _ := strings.Cut(p.FullName, "/")
			if !validPath(owner) || !validPath(name) {
				sub.Error().
					Str("full_name", p.FullName).
					Msg("invalid Gitee repository path")
				continue
			}
			if seen[p.FullName] || !p.matches(repo.Filter) {
				continue
			}
			if slices.Contains(repo.ExcludeOrgs, owner) || len(orgs) > 0 && owner != selectedUser && owner != login && !slices.Contains(orgs, owner) {
				continue
			}
			if exclude[name] {
				continue
			}
			if len(include) > 0 && !include[name] {
				continue
			}
			seen[p.FullName] = true
			cloneURL, sshURL := c.cloneURLs(p.FullName)
			// Gitee HTTPS clone requires the token owner's login as the username.
			origin := repo
			if login != "" {
				origin.User = login
			}
			r := types.Repo{
				Name:        name,
				URL:         cloneURL,
				SSHURL:      sshURL,
				Token:       c.token,
				Origin:      origin,
				Owner:       owner,
				Hoster:      types.GetHost(repo.URL),
				Description: p.Description,
				Private:     p.Private || p.Internal,
			}
			if repo.Issues && p.HasIssues {
				r.Issues, err = c.issues(p.FullName)
				if err != nil {
					sub.Error().
						Msg(err.Error())
				}
			}
			repos = append(repos, r)
			wikiOrigin := origin
			wikiToken := c.token
			if login != "" {
				wikiOrigin.Username = login
				wikiOrigin.Password = c.token
				wikiToken = ""
			}
			if repo.Wiki && p.HasWiki && types.StatRemoteWithGit(r.URL, r.SSHURL, wikiToken, wikiOrigin, conf.GitCMD) {
				wikiURL, wikiSSHURL := c.cloneURLs(p.FullName + ".wiki")
				repos = append(repos, types.Repo{
					Name:        name + ".wiki",
					URL:         wikiURL,
					SSHURL:      wikiSSHURL,
					Token:       c.token,
					Origin:      origin,
					Owner:       owner,
					Hoster:      types.GetHost(repo.URL),
					Description: p.Description,
					Private:     p.Private || p.Internal,
				})
			}
		}
	}
	return repos, ran
}

// GetOrCreate returns the destination's clone URL and the token owner's Git login,
// creating the repository if needed.
func GetOrCreate(destination types.GenRepo, repo types.Repo) (string, string, error) {
	token := destination.GetToken()
	if token == "" {
		return "", "", errors.New("gitee destination requires a token")
	}
	c := newClient(destination.URL, token)
	login, err := c.login()
	if err != nil {
		return "", "", err
	}
	owner, endpoint := login, "/user/repos"
	if destination.Organization != "" {
		owner, endpoint = destination.Organization, "/orgs/"+url.PathEscape(destination.Organization)+"/repos"
	}
	if !validPath(owner) || !validPath(repo.Name) {
		return "", "", errors.New("invalid gitee repository path")
	}
	fullName := owner + "/" + repo.Name
	var p project
	_, err = c.request(http.MethodGet, "/repos/"+fullName, nil, &p)
	created := false
	private := getRepoVisibility(destination.Visibility.Repositories, repo.Private)
	if errors.Is(err, errNotFound) {
		createPrivate := private
		// Gitee only permits private repositories when creating under a personal account.
		if destination.Organization == "" {
			createPrivate = true
		}
		_, err = c.request(http.MethodPost, endpoint, url.Values{
			"name":        {repo.Name},
			"path":        {repo.Name},
			"description": {repo.Description},
			"private":     {strconv.FormatBool(createPrivate)},
		}, &p)
		if err != nil {
			return "", "", err
		}
		created = true
	}
	if err != nil {
		return "", "", err
	}
	createdPersonal := created && destination.Organization == ""
	createdOrgMismatch := created && destination.Organization != "" && p.Private != private
	if !strings.EqualFold(p.FullName, fullName) || createdPersonal && !p.Private || createdOrgMismatch {
		err = fmt.Errorf("gitee destination %s has unexpected path or visibility", fullName)
		if created {
			err = errors.Join(err, c.deleteRepo(fullName))
		}
		return "", "", err
	}
	cloneURL, sshURL := c.cloneURLs(p.FullName)
	if destination.SSH {
		return sshURL, login, nil
	}
	return cloneURL, login, nil
}

// Publish makes a personal destination public after the repository has content.
// Gitee rejects publishing an empty repository.
func Publish(destination types.GenRepo, repo types.Repo) error {
	if destination.Organization != "" || getRepoVisibility(destination.Visibility.Repositories, repo.Private) {
		return nil
	}
	token := destination.GetToken()
	if token == "" {
		return errors.New("gitee destination requires a token")
	}
	c := newClient(destination.URL, token)
	login, err := c.login()
	if err != nil {
		return err
	}
	if !validPath(login) || !validPath(repo.Name) {
		return errors.New("invalid gitee repository path")
	}
	fullName := login + "/" + repo.Name
	var p project
	if _, err = c.request(http.MethodGet, "/repos/"+fullName, nil, &p); err != nil {
		return err
	}
	if !p.Private {
		return nil
	}
	if _, err = c.request(http.MethodPatch, "/repos/"+fullName, url.Values{
		"name":    {repo.Name},
		"private": {"false"},
	}, &p); err != nil {
		return err
	}
	if p.Private {
		return fmt.Errorf("gitee destination %s has unexpected path or visibility", fullName)
	}
	return nil
}
