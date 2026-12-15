package gogs

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cooperspencer/gickup/types"
)

//nolint:paralleltest // Get mutates package-level logger.
func TestGetOrgReposDoesNotLoopInfinitely(t *testing.T) {
	orgCalls := map[string]int{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/user/repos":
			if err := json.NewEncoder(w).Encode([]map[string]any{}); err != nil {
				t.Errorf("encode user repos: %v", err)
			}
		case "/api/v1/user/orgs":
			if err := json.NewEncoder(w).Encode([]map[string]any{
				{"id": 1, "username": "org-a"},
				{"id": 2, "username": "org-b"},
			}); err != nil {
				t.Errorf("encode orgs: %v", err)
			}
		case "/api/v1/orgs/org-a/repos":
			orgCalls["org-a"]++
			if err := json.NewEncoder(w).Encode([]map[string]any{
				{
					"name":      "repo-a",
					"clone_url": "http://example.com/org-a/repo-a.git",
					"ssh_url":   "git@example.com:org-a/repo-a.git",
					"owner":     map[string]any{"username": "org-a"},
				},
			}); err != nil {
				t.Errorf("encode org-a repos: %v", err)
			}
		case "/api/v1/orgs/org-b/repos":
			orgCalls["org-b"]++
			if err := json.NewEncoder(w).Encode([]map[string]any{
				{
					"name":      "repo-b",
					"clone_url": "http://example.com/org-b/repo-b.git",
					"ssh_url":   "git@example.com:org-b/repo-b.git",
					"owner":     map[string]any{"username": "org-b"},
				},
			}); err != nil {
				t.Errorf("encode org-b repos: %v", err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	// Without includeorgs: each org should be fetched exactly once (no infinite pagination loop).
	repos, ran := Get(&types.Conf{
		Source: types.Source{
			Gogs: []types.GenRepo{{URL: server.URL, Token: "tok"}},
		},
	})
	if !ran {
		t.Fatal("expected ran = true")
	}
	if len(repos) != 2 {
		t.Fatalf("got %d repos, want 2: %+v", len(repos), repos)
	}
	if orgCalls["org-a"] != 1 || orgCalls["org-b"] != 1 {
		t.Fatalf("unexpected org call counts: %+v", orgCalls)
	}

	// With includeorgs: non-matching org-b must be skipped without looping.
	orgCalls = map[string]int{}
	repos, ran = Get(&types.Conf{
		Source: types.Source{
			Gogs: []types.GenRepo{{URL: server.URL, Token: "tok", IncludeOrgs: []string{"org-a"}}},
		},
	})
	if !ran {
		t.Fatal("expected ran = true")
	}
	if len(repos) != 1 || repos[0].Name != "repo-a" {
		t.Fatalf("got repos %+v, want only repo-a", repos)
	}
	if orgCalls["org-a"] != 1 || orgCalls["org-b"] != 0 {
		t.Fatalf("unexpected org call counts with includeorgs: %+v", orgCalls)
	}
}

//nolint:paralleltest // Backup and GetOrCreate mutate package-level logger.
func TestBackupAndGetOrCreateCreateOrgWithoutPanic(t *testing.T) {
	orgCreated := false

	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/user":
			if err := json.NewEncoder(w).Encode(map[string]any{"id": 1, "username": "alice"}); err != nil {
				t.Errorf("encode self: %v", err)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/users/new-org":
			http.NotFound(w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/user/orgs":
			orgCreated = true
			w.WriteHeader(http.StatusCreated)
			if err := json.NewEncoder(w).Encode(map[string]any{"id": 42, "username": "new-org"}); err != nil {
				t.Errorf("encode org: %v", err)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/new-org/demo":
			http.NotFound(w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/migrate":
			w.WriteHeader(http.StatusCreated)
			if err := json.NewEncoder(w).Encode(map[string]any{"id": 100, "name": "demo", "clone_url": server.URL + "/new-org/demo.git"}); err != nil {
				t.Errorf("encode migrated repo: %v", err)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/org/new-org/repos":
			w.WriteHeader(http.StatusCreated)
			if err := json.NewEncoder(w).Encode(map[string]any{"id": 101, "name": "demo", "clone_url": server.URL + "/new-org/demo.git"}); err != nil {
				t.Errorf("encode org repo: %v", err)
			}
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	dest := types.GenRepo{URL: server.URL, Token: "tok", User: "new-org", CreateOrg: true}
	repo := types.Repo{Name: "demo", URL: "https://example.com/alice/demo.git", Owner: "alice"}

	if ok := Backup(repo, dest, false); !ok {
		t.Fatal("Backup() returned false, want true")
	}
	if !orgCreated {
		t.Fatal("expected org creation to be invoked during Backup")
	}

	cloneURL, err := GetOrCreate(dest, repo)
	if err != nil {
		t.Fatalf("GetOrCreate() error = %v", err)
	}
	if cloneURL != server.URL+"/new-org/demo.git" {
		t.Fatalf("GetOrCreate() url = %q, want %q", cloneURL, server.URL+"/new-org/demo.git")
	}
}

//nolint:paralleltest // Get and GetOrCreate mutate package-level logger.
func TestGetDeduplicatesAndFiltersOrgReposFromListMyReposAndSSH(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/user":
			if err := json.NewEncoder(w).Encode(map[string]any{"id": 1, "username": "bob"}); err != nil {
				t.Errorf("encode self: %v", err)
			}
		case "/api/v1/user/repos":
			// Real Gogs returns org repos alongside personal repos here.
			if err := json.NewEncoder(w).Encode([]map[string]any{
				{"name": "personal", "clone_url": server.URL + "/bob/personal.git", "ssh_url": "git@ex:bob/personal.git", "owner": map[string]any{"username": "bob"}},
				{"name": "wanted-repo", "clone_url": server.URL + "/org-a/wanted-repo.git", "ssh_url": "git@ex:org-a/wanted-repo.git", "owner": map[string]any{"username": "org-a"}},
				{"name": "skipped-repo", "clone_url": server.URL + "/org-b/skipped-repo.git", "ssh_url": "git@ex:org-b/skipped-repo.git", "owner": map[string]any{"username": "org-b"}},
			}); err != nil {
				t.Errorf("encode user repos: %v", err)
			}
		case "/api/v1/user/orgs":
			if err := json.NewEncoder(w).Encode([]map[string]any{
				{"id": 10, "username": "org-a"},
				{"id": 11, "username": "org-b"},
			}); err != nil {
				t.Errorf("encode orgs: %v", err)
			}
		case "/api/v1/orgs/org-a/repos":
			if err := json.NewEncoder(w).Encode([]map[string]any{
				{"name": "wanted-repo", "clone_url": server.URL + "/org-a/wanted-repo.git", "ssh_url": "git@ex:org-a/wanted-repo.git", "owner": map[string]any{"username": "org-a"}},
			}); err != nil {
				t.Errorf("encode org-a repos: %v", err)
			}
		case "/api/v1/repos/bob/personal":
			if err := json.NewEncoder(w).Encode(map[string]any{"id": 1, "name": "personal", "clone_url": server.URL + "/bob/personal.git", "ssh_url": "git@ex:bob/personal.git"}); err != nil {
				t.Errorf("encode repo: %v", err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	repos, _ := Get(&types.Conf{
		Source: types.Source{
			Gogs: []types.GenRepo{{URL: server.URL, Token: "tok", IncludeOrgs: []string{"org-a"}}},
		},
	})
	if len(repos) != 2 {
		t.Fatalf("got %d repos (%+v), want 2 (personal + single wanted-repo)", len(repos), repos)
	}

	sshURL, err := GetOrCreate(types.GenRepo{URL: server.URL, Token: "tok", SSH: true}, types.Repo{Name: "personal"})
	if err != nil {
		t.Fatalf("GetOrCreate(SSH) error = %v", err)
	}
	if sshURL != "git@ex:bob/personal.git" {
		t.Fatalf("GetOrCreate(SSH) = %q, want git@ex:bob/personal.git", sshURL)
	}
}
