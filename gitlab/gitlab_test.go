package gitlab

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cooperspencer/gickup/types"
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
		switch r.URL.Path {
		case "/api/v4/user":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "username": "alice"})
		case "/api/v4/users":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "username": "alice"}})
		case "/api/v4/projects":
			if r.URL.Query().Get("page") == "1" {
				_ = json.NewEncoder(w).Encode([]map[string]any{project})
			} else {
				_ = json.NewEncoder(w).Encode([]map[string]any{})
			}
		case "/api/v4/groups":
			if r.URL.Query().Get("page") == "1" {
				_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 10, "full_path": "mygroup"}})
			} else {
				_ = json.NewEncoder(w).Encode([]map[string]any{})
			}
		case "/api/v4/groups/10/projects":
			if r.URL.Query().Get("page") == "1" {
				_ = json.NewEncoder(w).Encode([]map[string]any{project})
			} else {
				_ = json.NewEncoder(w).Encode([]map[string]any{})
			}
		case "/api/v4/projects/1/languages":
			_ = json.NewEncoder(w).Encode(map[string]float32{"Go": 100})
		case "/api/v4/projects/alice%2Fdemo", "/api/v4/projects/alice/demo":
			_ = json.NewEncoder(w).Encode(project)
		default:
			http.NotFound(w, r)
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
