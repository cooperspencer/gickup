package gitlab

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cooperspencer/gickup/types"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	gitlab "gitlab.com/gitlab-org/api/client-go"
)

func TestGetRepoVisibility(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		configured    string
		sourcePrivate bool
		want          gitlab.VisibilityValue
	}{
		{name: "private overrides public source", configured: "private", want: gitlab.PrivateVisibility},
		{name: "public overrides private source", configured: "public", sourcePrivate: true, want: gitlab.PublicVisibility},
		{name: "empty follows private source", sourcePrivate: true, want: gitlab.PrivateVisibility},
		{name: "empty follows public source", want: gitlab.PublicVisibility},
		{name: "source follows private source", configured: "source", sourcePrivate: true, want: gitlab.PrivateVisibility},
		{name: "source follows public source", configured: "source", want: gitlab.PublicVisibility},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := getRepoVisibility(test.configured, test.sourcePrivate); got != test.want {
				t.Fatalf("getRepoVisibility(%q, %t) = %q, want %q", test.configured, test.sourcePrivate, got, test.want)
			}
		})
	}
}

//nolint:paralleltest // Mutates package-level issueRetryDelay and sub logger.
func TestGetIssuesNetworkErrorDoesNotPanic(t *testing.T) {
	origDelay := issueRetryDelay
	issueRetryDelay = time.Millisecond
	t.Cleanup(func() { issueRetryDelay = origDelay })

	var logs bytes.Buffer
	oldLogger := log.Logger
	log.Logger = zerolog.New(&logs)
	t.Cleanup(func() { log.Logger = oldLogger })

	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := server.URL
	server.Close()

	client, err := gitlab.NewClient("tok", gitlab.WithBaseURL(closedURL), gitlab.WithCustomRetryMax(0))
	if err != nil {
		t.Fatalf("gitlab.NewClient() error = %v", err)
	}

	issues := GetIssues(&gitlab.Project{ID: 1, Name: "demo"}, client, types.GenRepo{Issues: true})
	if len(issues) != 0 {
		t.Fatalf("expected 0 issues on network error, got %d", len(issues))
	}
	if got := strings.Count(logs.String(), `"level":"error"`); got != 1 {
		t.Fatalf("got %d errors, want 1:\n%s", got, logs.String())
	}
}

//nolint:paralleltest // Get and GetOrCreate mutate package-level sub logger.
func TestGetCaseInsensitiveLanguageAndIncludeDeduplicationAndSSH(t *testing.T) {
	project := map[string]any{
		"id":                      1,
		"name":                    "demo",
		"path":                    "demo",
		"path_with_namespace":     "mygroup/demo",
		"http_url_to_repo":        "https://gitlab.example.com/mygroup/demo.git",
		"ssh_url_to_repo":         "git@gitlab.example.com:mygroup/demo.git",
		"visibility":              "private",
		"repository_access_level": "enabled",
		"namespace":               map[string]any{"full_path": "mygroup", "kind": "group"},
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var payload any
		switch r.URL.Path {
		case "/api/v4/user":
			payload = map[string]any{"id": 1, "username": "alice"}
		case "/api/v4/users":
			payload = []map[string]any{{"id": 1, "username": "alice"}}
		case "/api/v4/projects":
			if r.URL.Query().Get("page") == "1" {
				payload = []map[string]any{project}
			} else {
				payload = []map[string]any{}
			}
		case "/api/v4/groups":
			if r.URL.Query().Get("page") == "1" {
				payload = []map[string]any{{"id": 10, "full_path": "mygroup"}}
			} else {
				payload = []map[string]any{}
			}
		case "/api/v4/groups/10/projects":
			if r.URL.Query().Get("page") == "1" {
				payload = []map[string]any{project}
			} else {
				payload = []map[string]any{}
			}
		case "/api/v4/projects/1/languages":
			payload = map[string]float32{"Go": 100}
		case "/api/v4/projects/alice%2Fdemo", "/api/v4/projects/alice/demo":
			payload = project
		default:
			http.NotFound(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(payload); err != nil {
			t.Errorf("encode response for %s: %v", r.URL.Path, err)
		}
	}))
	defer server.Close()

	repos, ran := Get(&types.Conf{
		Source: types.Source{
			Gitlab: []types.GenRepo{{
				URL:     server.URL,
				Token:   "tok",
				Include: []string{"demo"},
				Filter:  types.Filter{Languages: []string{"Go"}},
			}},
		},
	})
	if !ran {
		t.Fatal("expected ran = true")
	}
	if len(repos) != 1 {
		t.Fatalf("got %d repos (%+v), want exactly 1 deduplicated Go repo", len(repos), repos)
	}

	sshURL, err := GetOrCreate(types.GenRepo{URL: server.URL, Token: "tok", SSH: true}, types.Repo{Name: "demo"})
	if err != nil {
		t.Fatalf("GetOrCreate(SSH) error = %v", err)
	}
	if sshURL != "git@gitlab.example.com:mygroup/demo.git" {
		t.Fatalf("GetOrCreate(SSH) = %q, want git@gitlab.example.com:mygroup/demo.git", sshURL)
	}
}

//nolint:paralleltest // Get mutates package-level sub logger.
func TestGetIncludeOrgsListsGroupsTheUserIsNotAMemberOf(t *testing.T) {
	project := func(id int, group, name string) map[string]any {
		return map[string]any{
			"id":                      id,
			"name":                    name,
			"path":                    name,
			"path_with_namespace":     group + "/" + name,
			"http_url_to_repo":        "https://gitlab.example.com/" + group + "/" + name + ".git",
			"repository_access_level": "enabled",
			"wiki_enabled":            true,
			"namespace":               map[string]any{"full_path": group, "kind": "group"},
		}
	}

	tests := []struct {
		name         string
		sources      []types.GenRepo
		memberGroups []map[string]any
		want         []string
	}{
		{
			name:    "without token",
			sources: []types.GenRepo{{IncludeOrgs: []string{"gitlab-org"}}},
			want:    []string{"gitlab-org/api/client-go", "gitlab-org/docs", "gitlab-org/gitlab"},
		},
		{
			name:    "user is a group",
			sources: []types.GenRepo{{User: "gitlab-org", IncludeOrgs: []string{"gitlab-org"}, Include: []string{"client-go"}}},
			want:    []string{"gitlab-org/api/client-go"},
		},
		{
			name:    "subgroup only",
			sources: []types.GenRepo{{User: "alice", IncludeOrgs: []string{"gitlab-org/api"}}},
			want:    []string{"gitlab-org/api/client-go"},
		},
		{
			name:    "excluded subgroup",
			sources: []types.GenRepo{{User: "alice", IncludeOrgs: []string{"gitlab-org"}, ExcludeOrgs: []string{"gitlab-org/api"}}},
			want:    []string{"gitlab-org/docs", "gitlab-org/gitlab"},
		},
		{
			name:         "token with membership in the same group",
			sources:      []types.GenRepo{{User: "alice", Token: "tok", IncludeOrgs: []string{"gitlab-org"}}},
			memberGroups: []map[string]any{{"id": 11, "full_path": "gitlab-org/api"}, {"id": 12, "full_path": "other"}},
			want:         []string{"gitlab-org/api/client-go with token", "gitlab-org/gitlab with token", "other/docs with token"},
		},
		{
			name:         "token without includeorgs",
			sources:      []types.GenRepo{{User: "alice", Token: "tok"}},
			memberGroups: []map[string]any{{"id": 12, "full_path": "other"}},
			want:         []string{"other/docs with token", "other/tool with token"},
		},
		{
			name: "same group in two sources",
			sources: []types.GenRepo{
				{User: "alice", IncludeOrgs: []string{"gitlab-org"}, Include: []string{"client-go"}},
				{User: "alice", IncludeOrgs: []string{"gitlab-org"}},
			},
			want: []string{"gitlab-org/api/client-go", "gitlab-org/docs", "gitlab-org/gitlab"},
		},
		{
			name: "member source after a source without token",
			sources: []types.GenRepo{
				{IncludeOrgs: []string{"gitlab-org"}, Wiki: true},
				{User: "alice", Token: "tok", IncludeOrgs: []string{"gitlab-org"}},
			},
			memberGroups: []map[string]any{{"id": 11, "full_path": "gitlab-org/api"}},
			want:         []string{"gitlab-org/api/client-go with token", "gitlab-org/docs", "gitlab-org/gitlab"},
		},
		{
			name: "project left out by include in an earlier source",
			sources: []types.GenRepo{
				{User: "alice", Starred: true, Include: []string{"tool"}},
				{IncludeOrgs: []string{"gitlab-org/api"}, Wiki: true},
			},
			want: []string{"gitlab-org/api/client-go", "gitlab-org/api/client-go.wiki"},
		},
		{
			name:    "unknown user without includeorgs",
			sources: []types.GenRepo{{User: "gitlab-org"}},
			want:    []string{},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			projectRequests := map[string]int{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				payload := []map[string]any{}
				shared := r.URL.Query().Get("with_shared") != "false"
				firstPage := r.URL.Query().Get("page") == "" || r.URL.Query().Get("page") == "1"
				if firstPage {
					projectRequests[r.URL.Path]++
				}
				switch r.URL.Path {
				case "/api/v4/user":
					http.Error(w, "{}", http.StatusUnauthorized)
					return
				case "/api/v4/users":
					if r.URL.Query().Get("username") == "alice" {
						payload = append(payload, map[string]any{"id": 1, "username": "alice"})
					}
				case "/api/v4/users/1/projects", "/api/v4/groups/11/descendant_groups":
				case "/api/v4/groups":
					if firstPage {
						payload = append(payload, test.memberGroups...)
					}
				case "/api/v4/groups/gitlab-org":
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 10, "full_path": "gitlab-org"})
					return
				case "/api/v4/groups/gitlab-org/api":
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 11, "full_path": "gitlab-org/api"})
					return
				case "/api/v4/groups/10/descendant_groups":
					payload = append(payload, map[string]any{"id": 11, "full_path": "gitlab-org/api"})
				case "/api/v4/groups/10/projects":
					if firstPage {
						payload = append(payload, project(1, "gitlab-org", "gitlab"), project(4, "gitlab-org", "docs"))
						if shared {
							payload = append(payload, project(2, "gitlab-org/api", "client-go"))
						}
					}
				case "/api/v4/projects/2/wikis":
					payload = append(payload, map[string]any{"slug": "home"})
				case "/api/v4/groups/11/projects", "/api/v4/users/1/starred_projects":
					if firstPage {
						payload = append(payload, project(2, "gitlab-org/api", "client-go"))
					}
				case "/api/v4/groups/12/projects":
					if firstPage {
						payload = append(payload, project(3, "other", "tool"))
						if shared {
							// Reached through the member group, so that group stays the owner.
							payload = append(payload, project(4, "gitlab-org", "docs"))
						}
					}
				default:
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(payload)
			}))
			defer server.Close()

			for i := range test.sources {
				test.sources[i].URL = server.URL
			}
			repos, _ := Get(&types.Conf{Source: types.Source{Gitlab: test.sources}})

			got := []string{}
			for _, repo := range repos {
				name := repo.Owner + "/" + repo.Name
				if repo.Token != "" {
					name += " with token"
				}
				got = append(got, name)
			}
			slices.Sort(got)
			if !slices.Equal(got, test.want) {
				t.Fatalf("got %v, want %v", got, test.want)
			}
			if requests := projectRequests["/api/v4/groups/11/projects"]; requests > len(test.sources) {
				t.Fatalf("projects of gitlab-org/api were listed %d times, want at most %d", requests, len(test.sources))
			}
		})
	}
}

//nolint:paralleltest // Backup uses the global logger.
func TestBackupExistingProject(t *testing.T) {
	tests := []struct {
		name      string
		importURL string
		want      bool
	}{
		{name: "same repository", importURL: "https://github.com/alice/app.git", want: true},
		{name: "same repository with credentials", importURL: "https://alice@GitHub.com/Alice/app", want: true},
		{name: "unknown origin", importURL: "", want: true},
		{name: "another repository with the same name", importURL: "https://github.com/bob/app.git", want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `[{"id":1,"name":"app","import_url":%q}]`, test.importURL)
			}))
			defer server.Close()

			repo := types.Repo{Name: "app", Owner: "alice", URL: "https://github.com/alice/app.git"}
			if got := Backup(repo, types.GenRepo{URL: server.URL, Token: "token"}, false); got != test.want {
				t.Fatalf("Backup() = %t, want %t", got, test.want)
			}
		})
	}
}
