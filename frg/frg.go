package frg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cooperspencer/gickup/logger"
	"github.com/cooperspencer/gickup/types"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

const (
	pageLimit             = 100
	defaultMirrorInterval = "8h"
	defaultHTTPTimeout    = 30 * time.Second
)

// issueRetryDelay is the pause between failed issue-fetch attempts; tests shorten it.
var issueRetryDelay = 5 * time.Second

type apiError struct {
	statusCode int
	endpoint   string
	message    string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s returned %d: %s", e.endpoint, e.statusCode, e.message)
}

func isStatus(err error, code int) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.statusCode == code
}

type user struct {
	Name     string `json:"name"`
	FullName string `json:"full_name"`
	Email    string `json:"email"`
	Admin    bool   `json:"admin"`
	Org      bool   `json:"org"`
}

type org struct {
	Name     string `json:"name"`
	FullName string `json:"full_name"`
	Org      bool   `json:"org"`
	Role     string `json:"role"`
}

type repository struct {
	FullName      string    `json:"full_name"`
	Owner         string    `json:"owner"`
	Name          string    `json:"name"`
	Description   string    `json:"description"`
	Private       bool      `json:"private"`
	DefaultBranch string    `json:"default_branch"`
	ForkOf        string    `json:"fork_of"`
	LFS           bool      `json:"lfs"`
	Mirror        bool      `json:"mirror"`
	OwnerOrg      bool      `json:"owner_org"`
	SSHURL        string    `json:"ssh_url"`
	HTTPURL       string    `json:"http_url"`
	HasWiki       bool      `json:"has_wiki"`
	WikiSSHURL    string    `json:"wiki_ssh_url"`
	WikiHTTPURL   string    `json:"wiki_http_url"`
	Created       time.Time `json:"created_at"`
	Updated       time.Time `json:"updated_at"`
}

type issue struct {
	Number   int64     `json:"number"`
	Title    string    `json:"title"`
	Body     string    `json:"body"`
	State    string    `json:"state"`
	Author   string    `json:"author"`
	Labels   []string  `json:"labels"`
	Comments int       `json:"comments"`
	Created  time.Time `json:"created_at"`
	Updated  time.Time `json:"updated_at"`
}

type comment struct {
	ID      int64     `json:"id"`
	Author  string    `json:"author"`
	Body    string    `json:"body"`
	Review  string    `json:"review,omitempty"`
	Path    string    `json:"path,omitempty"`
	Line    int       `json:"line,omitempty"`
	Created time.Time `json:"created_at"`
}

// Issue wraps an frg issue together with its comments for local JSON backup.
type Issue struct {
	issue

	CommentList []comment `json:"comment_list,omitempty"`
}

type mirror struct {
	ID        int64  `json:"id"`
	Direction string `json:"direction"`
	URL       string `json:"url"`
	Username  string `json:"username"`
	Interval  string `json:"interval"`
	RunCI     bool   `json:"run_ci"`
	LastError string `json:"last_error"`
}

type mirrorRequest struct {
	URL      string `json:"url"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	Interval string `json:"interval,omitempty"`
	RunCI    bool   `json:"run_ci,omitempty"`
}

type createRepoRequest struct {
	Owner       string         `json:"owner,omitempty"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Private     bool           `json:"private"`
	LFS         bool           `json:"lfs,omitempty"`
	Mirror      *mirrorRequest `json:"mirror,omitempty"`
}

type patchRepoRequest struct {
	LFS *bool `json:"lfs,omitempty"`
}

type patchMirrorRequest struct {
	Interval string `json:"interval,omitempty"`
}

type createOrgRequest struct {
	Name string `json:"name"`
}

type client struct {
	base  string
	token string
	http  *http.Client
}

func newClient(baseURL, token string) *client {
	return &client{
		base:  strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token: strings.TrimSpace(token),
		http:  &http.Client{Timeout: defaultHTTPTimeout},
	}
}

func (c *client) do(method, path string, query url.Values, payload any) ([]byte, error) {
	endpoint := c.base + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}

	var bodyReader io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(context.Background(), method, endpoint, bodyReader)
	if err != nil {
		return nil, err
	}

	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		msg := strings.TrimSpace(string(body))
		var errBody struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &errBody) == nil && errBody.Error != "" {
			msg = errBody.Error
		}
		return nil, &apiError{
			statusCode: resp.StatusCode,
			endpoint:   endpoint,
			message:    msg,
		}
	}

	return body, nil
}

func (c *client) getSelf() (user, error) {
	var u user
	body, err := c.do(http.MethodGet, "/api/v1/user", nil, nil)
	if err != nil {
		return u, err
	}
	return u, json.Unmarshal(body, &u)
}

func (c *client) getUser(name string) (user, error) {
	var u user
	body, err := c.do(http.MethodGet, "/api/v1/users/"+url.PathEscape(name), nil, nil)
	if err != nil {
		return u, err
	}
	return u, json.Unmarshal(body, &u)
}

func (c *client) listUserOrgs() ([]org, error) {
	body, err := c.do(http.MethodGet, "/api/v1/user/orgs", nil, nil)
	if err != nil {
		return nil, err
	}
	var orgs []org
	return orgs, json.Unmarshal(body, &orgs)
}

func (c *client) createOrg(name string) (user, error) {
	var u user
	body, err := c.do(http.MethodPost, "/api/v1/orgs", nil, createOrgRequest{Name: name})
	if err != nil {
		return u, err
	}
	return u, json.Unmarshal(body, &u)
}

func (c *client) listRepos(owner string) ([]repository, error) {
	all := []repository{}
	for page := 1; ; page++ {
		query := url.Values{}
		query.Set("page", strconv.Itoa(page))
		query.Set("limit", strconv.Itoa(pageLimit))
		if owner != "" {
			query.Set("owner", owner)
		}

		body, err := c.do(http.MethodGet, "/api/v1/repos", query, nil)
		if err != nil {
			return nil, err
		}

		batch := []repository{}
		if err := json.Unmarshal(body, &batch); err != nil {
			return nil, err
		}

		all = append(all, batch...)
		if len(batch) < pageLimit {
			break
		}
	}
	return all, nil
}

func (c *client) getRepo(owner, name string) (repository, error) {
	var r repository
	path := fmt.Sprintf("/api/v1/repos/%s/%s", url.PathEscape(owner), url.PathEscape(name))
	body, err := c.do(http.MethodGet, path, nil, nil)
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(body, &r)
}

func (c *client) createRepo(req createRepoRequest) (repository, error) {
	var r repository
	body, err := c.do(http.MethodPost, "/api/v1/repos", nil, req)
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(body, &r)
}

func (c *client) patchRepo(owner, name string, req patchRepoRequest) (repository, error) {
	var r repository
	path := fmt.Sprintf("/api/v1/repos/%s/%s", url.PathEscape(owner), url.PathEscape(name))
	body, err := c.do(http.MethodPatch, path, nil, req)
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(body, &r)
}

func (c *client) listMirrors(owner, name string) ([]mirror, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/mirrors", url.PathEscape(owner), url.PathEscape(name))
	body, err := c.do(http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, err
	}
	var ms []mirror
	return ms, json.Unmarshal(body, &ms)
}

func (c *client) patchMirror(owner, name string, id int64, req patchMirrorRequest) (mirror, error) {
	var m mirror
	path := fmt.Sprintf("/api/v1/repos/%s/%s/mirrors/%d", url.PathEscape(owner), url.PathEscape(name), id)
	body, err := c.do(http.MethodPatch, path, nil, req)
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(body, &m)
}

func (c *client) syncMirror(owner, name string, id int64) error {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/mirrors/%d/sync", url.PathEscape(owner), url.PathEscape(name), id)
	_, err := c.do(http.MethodPost, path, nil, nil)
	return err
}

func (c *client) listIssuesPage(owner, name string, page int) ([]issue, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues", url.PathEscape(owner), url.PathEscape(name))
	query := url.Values{}
	query.Set("state", "all")
	query.Set("page", strconv.Itoa(page))
	query.Set("limit", strconv.Itoa(pageLimit))

	body, err := c.do(http.MethodGet, path, query, nil)
	if err != nil {
		return nil, err
	}
	var batch []issue
	return batch, json.Unmarshal(body, &batch)
}

func (c *client) listIssueComments(owner, name string, number int64) ([]comment, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/comments", url.PathEscape(owner), url.PathEscape(name), number)
	body, err := c.do(http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, err
	}
	var comments []comment
	return comments, json.Unmarshal(body, &comments)
}

func getRepoVisibility(visibility string, private bool) bool {
	switch strings.ToLower(strings.TrimSpace(visibility)) {
	case "public":
		return false
	case "private":
		return true
	default:
		return private
	}
}

func parseMirrorInterval(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" {
		return 0, nil
	}
	if n, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil {
			return 0, fmt.Errorf("invalid interval %q", s)
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid interval %q", s)
	}
	return d, nil
}

func intervalsEqual(a, b string) bool {
	da, errA := parseMirrorInterval(a)
	db, errB := parseMirrorInterval(b)
	if errA != nil || errB != nil {
		return strings.TrimSpace(a) == strings.TrimSpace(b)
	}
	return da == db
}

func resolveOwner(cl *client, dest types.GenRepo, repo types.Repo, dry bool) (string, error) {
	me, err := cl.getSelf()
	if err != nil {
		return "", err
	}

	target := dest.User
	if target == "" {
		target = dest.Organization
	}
	if target == "" && dest.CreateOrg {
		target = repo.Owner
	}
	if target == "" {
		return me.Name, nil
	}

	if strings.EqualFold(target, me.Name) {
		return me.Name, nil
	}

	existing, err := cl.getUser(target)
	if err == nil {
		return existing.Name, nil
	}

	if isStatus(err, http.StatusNotFound) && dest.CreateOrg {
		if dry {
			return target, nil
		}
		created, createErr := cl.createOrg(target)
		if createErr != nil {
			return "", createErr
		}
		return created.Name, nil
	}

	return "", err
}

func fallbackHTTPURL(base, owner, name string) string {
	return fmt.Sprintf("%s/%s/%s.git", base, owner, name)
}

func getIssues(cl *client, r repository, conf types.GenRepo, sub zerolog.Logger) map[string]interface{} {
	issues := map[string]interface{}{}
	if !conf.Issues {
		return issues
	}

	page := 1
	errorCount := 0
	for {
		batch, err := cl.listIssuesPage(r.Owner, r.Name, page)
		if err != nil {
			if isStatus(err, http.StatusForbidden) {
				sub.Error().Err(err).Str("repo", r.Name).Msg("can't fetch issues")
				return issues
			}
			if errorCount < 5 {
				sub.Warn().Err(err).Str("repo", r.Name).Msg("can't fetch issues")
				time.Sleep(issueRetryDelay)
				errorCount++
				continue
			}
			sub.Error().Err(err).Str("repo", r.Name).Msg("can't fetch issues")
			return issues
		}

		for _, iss := range batch {
			entry := Issue{issue: iss}
			if iss.Comments > 0 {
				comments, commentErr := cl.listIssueComments(r.Owner, r.Name, iss.Number)
				if commentErr != nil {
					sub.Warn().Err(commentErr).Str("repo", r.Name).Int64("issue", iss.Number).Msg("can't fetch issue comments")
				} else {
					entry.CommentList = comments
				}
			}
			issues[strconv.FormatInt(iss.Number, 10)] = entry
		}

		if len(batch) < pageLimit {
			break
		}
		page++
	}

	return issues
}

// Get lists repositories from every configured frg source.
func Get(conf *types.Conf) ([]types.Repo, bool) {
	ran := false
	repos := []types.Repo{}

	for _, repo := range conf.Source.FRG {
		ran = true

		if strings.TrimSpace(repo.URL) == "" {
			log.Error().
				Str("stage", "frg").
				Msg("no url configured")
			continue
		}

		base := strings.TrimRight(strings.TrimSpace(repo.URL), "/")
		sub := logger.CreateSubLogger("stage", "frg", "url", base)

		if err := repo.Filter.ParseDuration(); err != nil {
			sub.Warn().Msg(err.Error())
		}

		token := repo.GetToken()
		cl := newClient(base, token)

		include := types.GetMap(repo.Include)
		exclude := types.GetMap(repo.Exclude)
		includeOrgs := types.GetMap(repo.IncludeOrgs)
		excludeOrgs := types.GetMap(repo.ExcludeOrgs)

		discovered := []repository{}
		fetchedOrgs := map[string]bool{}
		fetchOrgRepos := func(orgName string) {
			key := strings.ToLower(orgName)
			if fetchedOrgs[key] || excludeOrgs[orgName] {
				return
			}
			if len(includeOrgs) > 0 && !includeOrgs[orgName] {
				return
			}
			fetchedOrgs[key] = true

			orgRepos, err := cl.listRepos(orgName)
			if err != nil {
				sub.Error().Str("org", orgName).Msg(err.Error())
				return
			}
			discovered = append(discovered, orgRepos...)
		}

		switch {
		case repo.User == "" && token != "":
			sub.Info().Msg("grabbing my repositories")

			me, err := cl.getSelf()
			if err != nil {
				sub.Error().Msg(err.Error())
				continue
			}

			userRepos, err := cl.listRepos(me.Name)
			if err != nil {
				sub.Error().Msg(err.Error())
				continue
			}
			discovered = append(discovered, userRepos...)

			orgs, err := cl.listUserOrgs()
			if err != nil {
				sub.Error().Msg(err.Error())
			} else {
				for _, o := range orgs {
					fetchOrgRepos(o.Name)
				}
			}

			for _, orgName := range repo.IncludeOrgs {
				fetchOrgRepos(orgName)
			}

		case repo.User != "":
			sub.Info().Msgf("grabbing repositories from %s", repo.User)

			userRepos, err := cl.listRepos(repo.User)
			if err != nil {
				sub.Error().Msg(err.Error())
				continue
			}
			discovered = append(discovered, userRepos...)

			if token != "" {
				if me, err := cl.getSelf(); err == nil && strings.EqualFold(me.Name, repo.User) {
					orgs, orgErr := cl.listUserOrgs()
					if orgErr != nil {
						sub.Error().Msg(orgErr.Error())
					} else {
						for _, o := range orgs {
							fetchOrgRepos(o.Name)
						}
					}
				}
			}

			for _, orgName := range repo.IncludeOrgs {
				fetchOrgRepos(orgName)
			}

		default:
			sub.Info().Msg("grabbing public repositories")

			allRepos, err := cl.listRepos("")
			if err != nil {
				sub.Error().Msg(err.Error())
				continue
			}
			for _, r := range allRepos {
				if r.OwnerOrg {
					if excludeOrgs[r.Owner] {
						continue
					}
					if len(includeOrgs) > 0 && !includeOrgs[r.Owner] {
						continue
					}
				}
				discovered = append(discovered, r)
			}
		}

		seen := map[string]bool{}
		for _, r := range discovered {
			repoKey := strings.ToLower(r.Owner + "/" + r.Name)
			if seen[repoKey] {
				continue
			}
			seen[repoKey] = true

			httpURL := r.HTTPURL
			if httpURL == "" {
				httpURL = fallbackHTTPURL(base, r.Owner, r.Name)
			}
			sub.Debug().Str("owner", r.Owner).Msg(httpURL)

			if repo.Filter.ExcludeForks && r.ForkOf != "" {
				continue
			}
			if repo.Filter.LastActivityDuration != 0 && !r.Updated.IsZero() && time.Since(r.Updated) > repo.Filter.LastActivityDuration {
				continue
			}
			if exclude[r.Name] {
				continue
			}
			if len(repo.Include) > 0 && !include[r.Name] {
				continue
			}

			repos = append(repos, types.Repo{
				Name:        r.Name,
				URL:         httpURL,
				SSHURL:      r.SSHURL,
				Token:       token,
				Origin:      repo,
				Owner:       r.Owner,
				Hoster:      types.GetHost(base),
				Description: r.Description,
				Private:     r.Private,
				Issues:      getIssues(cl, r, repo, sub),
				NoTokenUser: true,
			})

			if repo.Wiki && r.HasWiki {
				wikiHTTP := r.WikiHTTPURL
				if wikiHTTP == "" {
					wikiHTTP = types.DotGitRx.ReplaceAllString(httpURL, ".wiki.git")
				}
				wikiSSH := r.WikiSSHURL
				if wikiSSH == "" && r.SSHURL != "" {
					wikiSSH = types.DotGitRx.ReplaceAllString(r.SSHURL, ".wiki.git")
				}

				repos = append(repos, types.Repo{
					Name:        r.Name + ".wiki",
					URL:         wikiHTTP,
					SSHURL:      wikiSSH,
					Token:       token,
					Origin:      repo,
					Owner:       r.Owner,
					Hoster:      types.GetHost(base),
					Description: r.Description,
					Private:     r.Private,
					NoTokenUser: true,
				})
			}
		}
	}

	return repos, ran
}

func mirrorCredentials(r types.Repo) (string, string) {
	if r.Token != "" {
		if !r.NoTokenUser && r.Origin.User != "" {
			return r.Origin.User, r.Token
		}
		return "x-access-token", r.Token
	}
	if r.Origin.Username != "" || r.Origin.Password != "" {
		username := r.Origin.Username
		if username == "" {
			username = r.Origin.User
		}
		return username, r.Origin.Password
	}
	return "", ""
}

// Backup creates or syncs a native pull mirror of r on an frg destination.
func Backup(r types.Repo, d types.GenRepo, dry bool) bool {
	if strings.TrimSpace(d.URL) == "" {
		log.Error().
			Str("stage", "frg").
			Msg("no url configured")
		return false
	}

	base := strings.TrimRight(strings.TrimSpace(d.URL), "/")
	sub := logger.CreateSubLogger("stage", "frg", "url", base)
	sub.Info().Msgf("mirroring %s to %s", types.Blue(r.Name), base)

	mirrorInterval := defaultMirrorInterval
	if d.MirrorInterval != "" {
		mirrorInterval = d.MirrorInterval
	}
	if d.Mirror.MirrorInterval != "" {
		mirrorInterval = d.Mirror.MirrorInterval
	}

	cl := newClient(base, d.GetToken())

	targetOwner, err := resolveOwner(cl, d, r, dry)
	if err != nil {
		sub.Error().Msg(err.Error())
		return false
	}

	if dry {
		return true
	}

	existing, err := cl.getRepo(targetOwner, r.Name)
	if err != nil {
		if !isStatus(err, http.StatusNotFound) {
			sub.Error().Msg(err.Error())
			return false
		}

		remoteURL := r.URL
		if remoteURL == "" {
			remoteURL = r.SSHURL
		}
		authUser, authPass := mirrorCredentials(r)

		_, createErr := cl.createRepo(createRepoRequest{
			Owner:       targetOwner,
			Name:        r.Name,
			Description: r.Description,
			Private:     getRepoVisibility(d.Visibility.Repositories, r.Private),
			Mirror: &mirrorRequest{
				URL:      remoteURL,
				Username: authUser,
				Password: authPass,
				Interval: mirrorInterval,
			},
		})
		if createErr != nil {
			sub.Error().Msg(createErr.Error())
			return false
		}

		sub.Info().Msgf("mirrored %s to %s", types.Blue(r.Name), base)
		return true
	}

	if !existing.Mirror {
		sub.Info().Msgf("repository %s already exists and is not a pull mirror, skipping sync", types.Blue(r.Name))
		return true
	}

	mirrors, err := cl.listMirrors(targetOwner, existing.Name)
	if err != nil {
		sub.Error().Msg(err.Error())
		return false
	}

	var pullMirror *mirror
	for i := range mirrors {
		if mirrors[i].Direction == "pull" {
			pullMirror = &mirrors[i]
			break
		}
	}

	if pullMirror == nil {
		sub.Warn().Msgf("mirror of %s has no pull mirror entry", types.Blue(r.Name))
		return true
	}

	if mirrorInterval != "" && !intervalsEqual(mirrorInterval, pullMirror.Interval) {
		if _, err := parseMirrorInterval(mirrorInterval); err != nil {
			sub.Warn().Msgf("%s is not a valid duration!", mirrorInterval)
		} else {
			if _, err := cl.patchMirror(targetOwner, existing.Name, pullMirror.ID, patchMirrorRequest{
				Interval: mirrorInterval,
			}); err != nil {
				sub.Error().Err(err).Msgf("couldn't update %s", types.Red(r.Name))
				return false
			}
			sub.Info().Msgf("updated mirror interval and queued sync for %s.", types.Blue(r.Name))
			return true
		}
	}

	sub.Info().Msgf("mirror of %s already exists, syncing instead", types.Blue(r.Name))
	if err := cl.syncMirror(targetOwner, existing.Name, pullMirror.ID); err != nil {
		sub.Error().Msg(err.Error())
		return false
	}

	sub.Info().Msgf("successfully synced %s.", types.Blue(r.Name))
	return true
}

// GetOrCreate finds or creates a writable repository on an frg destination and
// returns its push URL (SSH when destination.SSH is true, otherwise HTTP).
func GetOrCreate(destination types.GenRepo, repo types.Repo) (string, error) {
	if strings.TrimSpace(destination.URL) == "" {
		return "", errors.New("no url configured")
	}

	base := strings.TrimRight(strings.TrimSpace(destination.URL), "/")
	cl := newClient(base, destination.GetToken())

	targetOwner, err := resolveOwner(cl, destination, repo, false)
	if err != nil {
		return "", err
	}

	remoteRepo, err := cl.getRepo(targetOwner, repo.Name)
	if err != nil {
		if !isStatus(err, http.StatusNotFound) {
			return "", err
		}

		remoteRepo, err = cl.createRepo(createRepoRequest{
			Owner:       targetOwner,
			Name:        repo.Name,
			Description: repo.Description,
			Private:     getRepoVisibility(destination.Visibility.Repositories, repo.Private),
			LFS:         destination.LFS,
		})
		if err != nil {
			return "", err
		}
	} else if destination.LFS && !remoteRepo.LFS {
		enableLFS := true
		updated, patchErr := cl.patchRepo(targetOwner, remoteRepo.Name, patchRepoRequest{LFS: &enableLFS})
		if patchErr != nil {
			return "", patchErr
		}
		remoteRepo = updated
	}

	if destination.SSH {
		if remoteRepo.SSHURL == "" {
			return "", errors.New("frg did not return an ssh_url for repository")
		}
		return remoteRepo.SSHURL, nil
	}

	if remoteRepo.HTTPURL != "" {
		return remoteRepo.HTTPURL, nil
	}

	return fallbackHTTPURL(base, targetOwner, repo.Name), nil
}
