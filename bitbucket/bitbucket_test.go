package bitbucket

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cooperspencer/gickup/types"
)

func TestExtractCloneURLs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		links    map[string]interface{}
		wantHTTP string
		wantSSH  string
	}{
		{
			name:  "nil links",
			links: nil,
		},
		{
			name: "reversed order ssh before https",
			links: map[string]interface{}{
				"clone": []interface{}{
					map[string]interface{}{"name": "ssh", "href": "git@bitbucket.org:org/repo.git"},
					map[string]interface{}{"name": "https", "href": "https://bitbucket.org/org/repo.git"},
				},
			},
			wantHTTP: "https://bitbucket.org/org/repo.git",
			wantSSH:  "git@bitbucket.org:org/repo.git",
		},
		{
			name: "only https link",
			links: map[string]interface{}{
				"clone": []interface{}{
					map[string]interface{}{"name": "https", "href": "https://bitbucket.org/org/repo.git"},
				},
			},
			wantHTTP: "https://bitbucket.org/org/repo.git",
		},
		{
			name: "malformed entries skipped safely",
			links: map[string]interface{}{
				"clone": []interface{}{
					"not-a-map",
					map[string]interface{}{"name": "https", "href": 123},
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			gotHTTP, gotSSH := extractCloneURLs(tc.links)
			if gotHTTP != tc.wantHTTP || gotSSH != tc.wantSSH {
				t.Fatalf("extractCloneURLs() = (%q, %q), want (%q, %q)", gotHTTP, gotSSH, tc.wantHTTP, tc.wantSSH)
			}
		})
	}
}

//nolint:paralleltest // Get mutates package-level logger.
func TestGetDoesNotExitOnAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	repos, ran := Get(&types.Conf{
		Source: types.Source{
			BitBucket: []types.GenRepo{{
				URL:          server.URL,
				Email:        "user@example.com",
				Password:     "pass",
				Organization: "my-workspace",
			}},
		},
	})
	if !ran {
		t.Fatal("expected ran = true")
	}
	if len(repos) != 0 {
		t.Fatalf("expected 0 repos, got %d", len(repos))
	}
}

//nolint:paralleltest // Get mutates package-level logger.
func TestGetHandlesMissingUpdatedOnAndSingleCloneLink(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repositories/my-workspace":
			if err := json.NewEncoder(w).Encode(map[string]any{
				"values": []map[string]any{
					{
						"name":        "demo",
						"description": "test",
						"is_private":  true,
						"links": map[string]any{
							"clone": []map[string]any{
								{"name": "https", "href": "https://bitbucket.org/my-workspace/demo.git"},
							},
						},
					},
				},
			}); err != nil {
				t.Errorf("encode repos: %v", err)
			}
		case "/workspaces":
			if err := json.NewEncoder(w).Encode(map[string]any{"values": []map[string]any{}}); err != nil {
				t.Errorf("encode workspaces: %v", err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	repos, ran := Get(&types.Conf{
		Source: types.Source{
			BitBucket: []types.GenRepo{{
				URL:          server.URL,
				Email:        "user@example.com",
				Password:     "pass",
				User:         "my-workspace",
				Organization: "my-workspace",
			}},
		},
	})
	if !ran {
		t.Fatal("expected ran = true")
	}
	if len(repos) != 1 || repos[0].URL != "https://bitbucket.org/my-workspace/demo.git" || repos[0].SSHURL != "" {
		t.Fatalf("unexpected repos: %+v", repos)
	}
}
