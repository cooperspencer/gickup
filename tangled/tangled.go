package tangled

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cooperspencer/gickup/logger"
	"github.com/cooperspencer/gickup/types"
)

const (
	defaultTangledURL = "https://tangled.org"
	repoCollection    = "sh.tangled.repo"
)

type recordResponse struct {
	Records []record `json:"records"`
	Cursor  string   `json:"cursor"`
}

type record struct {
	URI   string      `json:"uri"`
	Value recordValue `json:"value"`
}

type recordValue struct {
	Knot        string `json:"knot"`
	Name        string `json:"name"`
	Description string `json:"description"`
	CreatedAt   string `json:"createdAt"`
}

func normalizeURL(rawURL string) string {
	if strings.TrimSpace(rawURL) == "" {
		return defaultTangledURL
	}

	return strings.TrimRight(strings.TrimSpace(rawURL), "/")
}

func listRecordsURL(pds, did, cursor string) (string, error) {
	endpoint, err := url.Parse(strings.TrimRight(pds, "/") + "/xrpc/com.atproto.repo.listRecords")
	if err != nil {
		return "", err
	}

	query := endpoint.Query()
	query.Set("repo", did)
	query.Set("collection", repoCollection)
	query.Set("limit", "100")
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	endpoint.RawQuery = query.Encode()

	return endpoint.String(), nil
}

func listRepos(pds, did string) ([]record, error) {
	records := []record{}
	cursor := ""

	for {
		endpoint, err := listRecordsURL(pds, did, cursor)
		if err != nil {
			return nil, err
		}

		response, err := http.Get(endpoint)
		if err != nil {
			return nil, err
		}

		body, readErr := io.ReadAll(response.Body)
		response.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if response.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("tangled list records returned %s", response.Status)
		}

		var page recordResponse
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, err
		}

		records = append(records, page.Records...)
		if page.Cursor == "" {
			return records, nil
		}
		cursor = page.Cursor
	}
}

func repoName(item record) string {
	if name := strings.Trim(strings.TrimSpace(item.Value.Name), "/"); name != "" {
		return name
	}

	uri := strings.TrimRight(item.URI, "/")
	if slash := strings.LastIndex(uri, "/"); slash >= 0 && slash < len(uri)-1 {
		return uri[slash+1:]
	}

	return ""
}

func cloneURLs(site, owner, name, knot string) (string, string) {
	site = normalizeURL(site)
	httpsURL := fmt.Sprintf("%s/%s/%s", site, owner, name)
	host := types.GetHost(site)
	if knot = strings.TrimSpace(knot); knot != "" {
		host = knot
	}

	return httpsURL, fmt.Sprintf("git@%s:%s/%s", host, owner, name)
}

func createdTime(raw string) time.Time {
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}

	return parsed
}

// Get lists the Tangled repositories recorded for a DID.
// The source URL is the PDS. The user field is the DID whose sh.tangled.repo records are listed.
func Get(conf *types.Conf) ([]types.Repo, bool) {
	ran := false
	repos := []types.Repo{}

	for _, source := range conf.Source.Tangled {
		source.URL = normalizeURL(source.URL)
		sub := logger.CreateSubLogger("stage", "tangled", "url", source.URL)
		if err := source.Filter.ParseDuration(); err != nil {
			sub.Warn().Msg(err.Error())
		}
		ran = true

		did := strings.TrimSpace(source.User)
		if did == "" {
			sub.Error().Msg("tangled source requires user to be the account DID")
			continue
		}

		records, err := listRepos(source.URL, did)
		if err != nil {
			sub.Error().Msg(err.Error())
			continue
		}
		if len(records) == 0 {
			sub.Warn().Msgf("couldn't find any repositories for %s", did)
			continue
		}

		include := types.GetMap(source.Include)
		exclude := types.GetMap(source.Exclude)
		site := defaultTangledURL

		for _, item := range records {
			name := repoName(item)
			if name == "" || exclude[name] {
				continue
			}
			if len(include) > 0 && !include[name] {
				continue
			}
			if source.Filter.LastActivityDuration != 0 {
				created := createdTime(item.Value.CreatedAt)
				if !created.IsZero() && time.Since(created) > source.Filter.LastActivityDuration {
					continue
				}
			}

			httpsURL, sshURL := cloneURLs(site, did, name, item.Value.Knot)
			repos = append(repos, types.Repo{
				Name:        name,
				URL:         httpsURL,
				SSHURL:      sshURL,
				Token:       source.GetToken(),
				Origin:      source,
				Owner:       did,
				Hoster:      types.GetHost(site),
				Description: item.Value.Description,
			})
		}
	}

	return repos, ran
}
