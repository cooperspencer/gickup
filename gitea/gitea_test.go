package gitea

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cooperspencer/gickup/types"
)

//nolint:paralleltest // Get mutates package-level logger.
func TestGetStopsOnListUserReposError(t *testing.T) {
	listCalls := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/version":
			if err := json.NewEncoder(w).Encode(map[string]string{"version": "1.22.0"}); err != nil {
				t.Errorf("encode version: %v", err)
			}
		case "/api/v1/users/alice/repos":
			listCalls++
			w.WriteHeader(http.StatusInternalServerError)
			if err := json.NewEncoder(w).Encode(map[string]string{"message": "boom"}); err != nil {
				t.Errorf("encode error: %v", err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	repos, ran := Get(&types.Conf{
		Source: types.Source{
			Gitea: []types.GenRepo{{URL: server.URL, User: "alice"}},
		},
	})
	if !ran {
		t.Fatal("expected ran = true")
	}
	if len(repos) != 0 {
		t.Fatalf("expected 0 repos on error, got %d", len(repos))
	}
	if listCalls != 1 {
		t.Fatalf("ListUserRepos called %d times, want 1", listCalls)
	}
}

//nolint:paralleltest // Get mutates package-level logger.
func TestGetOrgReposWithIncludeOrgsDoesNotLoopInfinitely(t *testing.T) {
	orgCalls := map[string]int{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/version":
			if err := json.NewEncoder(w).Encode(map[string]string{"version": "1.22.0"}); err != nil {
				t.Errorf("encode version: %v", err)
			}
		case "/api/v1/user":
			if err := json.NewEncoder(w).Encode(map[string]any{"id": 1, "login": "alice"}); err != nil {
				t.Errorf("encode user: %v", err)
			}
		case "/api/v1/users/alice/repos":
			if err := json.NewEncoder(w).Encode([]map[string]any{}); err != nil {
				t.Errorf("encode repos: %v", err)
			}
		case "/api/v1/users/alice/orgs":
			if r.URL.Query().Get("page") == "1" || r.URL.Query().Get("page") == "" {
				if err := json.NewEncoder(w).Encode([]map[string]any{
					{"id": 10, "username": "wanted-org"},
					{"id": 11, "username": "skipped-org"},
				}); err != nil {
					t.Errorf("encode orgs: %v", err)
				}
			} else {
				if err := json.NewEncoder(w).Encode([]map[string]any{}); err != nil {
					t.Errorf("encode empty orgs: %v", err)
				}
			}
		case "/api/v1/orgs/wanted-org/repos":
			orgCalls["wanted-org"]++
			if r.URL.Query().Get("page") == "1" || r.URL.Query().Get("page") == "" {
				if err := json.NewEncoder(w).Encode([]map[string]any{
					{
						"name":      "org-repo",
						"clone_url": "http://example.com/wanted-org/org-repo.git",
						"ssh_url":   "git@example.com:wanted-org/org-repo.git",
						"owner":     map[string]any{"login": "wanted-org"},
					},
				}); err != nil {
					t.Errorf("encode org repos: %v", err)
				}
			} else {
				if err := json.NewEncoder(w).Encode([]map[string]any{}); err != nil {
					t.Errorf("encode empty org repos: %v", err)
				}
			}
		case "/api/v1/orgs/skipped-org/repos":
			orgCalls["skipped-org"]++
			if err := json.NewEncoder(w).Encode([]map[string]any{}); err != nil {
				t.Errorf("encode skipped org repos: %v", err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	repos, ran := Get(&types.Conf{
		Source: types.Source{
			Gitea: []types.GenRepo{{URL: server.URL, Token: "tok", IncludeOrgs: []string{"wanted-org"}}},
		},
	})
	if !ran {
		t.Fatal("expected ran = true")
	}
	if len(repos) != 1 || repos[0].Name != "org-repo" {
		t.Fatalf("got repos %+v, want only org-repo", repos)
	}
	if orgCalls["skipped-org"] != 0 {
		t.Fatalf("skipped-org was queried %d times, want 0", orgCalls["skipped-org"])
	}
}

//nolint:paralleltest // Get mutates package-level logger.
func TestGetInvalidURLDoesNotPanicWithEmptyUser(t *testing.T) {
	repos, ran := Get(&types.Conf{
		Source: types.Source{
			Gitea: []types.GenRepo{{URL: "://bad-url", Token: "tok"}},
		},
	})
	if !ran {
		t.Fatal("expected ran = true")
	}
	if len(repos) != 0 {
		t.Fatalf("expected 0 repos, got %d", len(repos))
	}
}

//nolint:paralleltest // Backup and GetOrCreate mutate package-level logger.
func TestBackupAndGetOrCreateCreateOrgWithoutPanic(t *testing.T) {
	orgCreated := false

	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/version":
			if err := json.NewEncoder(w).Encode(map[string]string{"version": "1.22.0"}); err != nil {
				t.Errorf("encode version: %v", err)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/user":
			if err := json.NewEncoder(w).Encode(map[string]any{"id": 1, "login": "alice"}); err != nil {
				t.Errorf("encode self: %v", err)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/users/new-org":
			http.NotFound(w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/orgs":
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
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/orgs/new-org/repos":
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

	if ok := Backup(repo, dest, true); !ok {
		t.Fatal("dry-run Backup() returned false, want true")
	}
	if orgCreated {
		t.Fatal("dry-run Backup sent an organization creation request")
	}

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

//nolint:paralleltest // Backup and GetOrCreate mutate package-level logger.
func TestBackupUpdatesMirrorIntervalAndReturnsTrueAndGetOrCreateSSH(t *testing.T) {
	patched := false
	synced := false

	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/version":
			if err := json.NewEncoder(w).Encode(map[string]string{"version": "1.22.0"}); err != nil {
				t.Errorf("encode version: %v", err)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/user":
			if err := json.NewEncoder(w).Encode(map[string]any{"id": 1, "login": "alice"}); err != nil {
				t.Errorf("encode self: %v", err)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/alice/demo":
			if err := json.NewEncoder(w).Encode(map[string]any{
				"id":              10,
				"name":            "demo",
				"mirror":          true,
				"mirror_interval": "8h0m0s",
				"clone_url":       server.URL + "/alice/demo.git",
				"ssh_url":         "git@example.com:alice/demo.git",
			}); err != nil {
				t.Errorf("encode repo: %v", err)
			}
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/repos/alice/demo":
			patched = true
			if err := json.NewEncoder(w).Encode(map[string]any{"id": 10, "name": "demo", "mirror": true, "mirror_interval": "4h0m0s"}); err != nil {
				t.Errorf("encode patch: %v", err)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/alice/demo/mirror-sync":
			synced = true
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	dest := types.GenRepo{
		URL:   server.URL,
		Token: "tok",
		Mirror: types.Mirror{
			MirrorInterval: "4h0m0s",
		},
	}
	repo := types.Repo{Name: "demo", URL: "https://example.com/alice/demo.git", Owner: "alice"}

	if ok := Backup(repo, dest, false); !ok {
		t.Fatal("Backup() returned false after updating MirrorInterval, want true")
	}
	if !patched || !synced {
		t.Fatalf("patched=%v synced=%v, want both true", patched, synced)
	}

	dest.SSH = true
	sshURL, err := GetOrCreate(dest, repo)
	if err != nil {
		t.Fatalf("GetOrCreate(SSH) error = %v", err)
	}
	if sshURL != "git@example.com:alice/demo.git" {
		t.Fatalf("GetOrCreate(SSH) = %q, want git@example.com:alice/demo.git", sshURL)
	}
}
