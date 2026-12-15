package onedev

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/cooperspencer/gickup/types"
)

func TestGetDeduplicatesOrgAndUserProjectsAndResolvesTokenFile(t *testing.T) {
	t.Parallel()

	tokenFile := filepath.Join(t.TempDir(), "token.txt")
	if err := os.WriteFile(tokenFile, []byte("secret-onedev-token\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var payload any
		switch r.URL.Path {
		case "/~api/users/me":
			payload = map[string]any{"id": 1, "name": "admin"}
		case "/~api/projects":
			q := r.URL.Query().Get("query")
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			switch {
			case offset > 0:
				payload = []map[string]any{}
			case strings.Contains(q, `children of "myorg"`):
				payload = []map[string]any{
					{"id": 10, "name": "child-a", "parentId": 1},
					{"id": 11, "name": "child-excluded", "parentId": 1},
				}
			case strings.Contains(q, `owned by "admin"`):
				// Real OneDev returns child-a here too; it must be deduplicated.
				payload = []map[string]any{
					{"id": 10, "name": "child-a", "parentId": 1},
					{"id": 12, "name": "personal", "parentId": 0},
				}
			default:
				payload = []map[string]any{}
			}
		case "/~api/projects/10/clone-url":
			payload = map[string]string{
				"http": "http://onedev.example/myorg/child-a.git",
				"ssh":  "ssh://onedev.example/myorg/child-a",
			}
		case "/~api/projects/12/clone-url":
			payload = map[string]string{
				"http": "http://onedev.example/personal.git",
				"ssh":  "ssh://onedev.example/personal",
			}
		default:
			http.NotFound(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(payload); err != nil {
			t.Errorf("encode %s: %v", r.URL.Path, err)
		}
	}))
	defer server.Close()

	repos, ran := Get(&types.Conf{
		Source: types.Source{
			OneDev: []types.GenRepo{{
				URL:         server.URL,
				TokenFile:   tokenFile,
				IncludeOrgs: []string{"myorg"},
				Exclude:     []string{"child-excluded"},
			}},
		},
	})
	if !ran {
		t.Fatal("expected ran = true")
	}
	if len(repos) != 2 {
		t.Fatalf("got %d repos (%+v), want 2 deduplicated repos", len(repos), repos)
	}
	if repos[0].Name != "child-a" || repos[0].Owner != "myorg" || repos[0].Token != "secret-onedev-token" {
		t.Fatalf("unexpected first repo: %+v", repos[0])
	}
	if repos[1].Name != "personal" || repos[1].Owner != "admin" || repos[1].Token != "secret-onedev-token" {
		t.Fatalf("unexpected second repo: %+v", repos[1])
	}
}

func TestGetOrCreateReturnsHTTPAndSSHURLs(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var payload any
		switch r.URL.Path {
		case "/~api/projects":
			payload = []map[string]any{{"id": 7, "name": "demo"}}
		case "/~api/projects/7/clone-url":
			payload = map[string]string{
				"http": "http://onedev.example/dest/demo.git",
				"ssh":  "ssh://onedev.example/dest/demo",
			}
		default:
			http.NotFound(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(payload); err != nil {
			t.Errorf("encode %s: %v", r.URL.Path, err)
		}
	}))
	defer server.Close()

	httpURL, err := GetOrCreate(types.GenRepo{URL: server.URL, Token: "tok", Organization: "dest"}, types.Repo{Name: "demo"})
	if err != nil || httpURL != "http://onedev.example/dest/demo.git" {
		t.Fatalf("GetOrCreate(HTTP) = (%q, %v), want http URL", httpURL, err)
	}

	sshURL, err := GetOrCreate(types.GenRepo{URL: server.URL, Token: "tok", Organization: "dest", SSH: true}, types.Repo{Name: "demo"})
	if err != nil || sshURL != "ssh://onedev.example/dest/demo" {
		t.Fatalf("GetOrCreate(SSH) = (%q, %v), want ssh URL", sshURL, err)
	}
}
