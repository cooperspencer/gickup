package frg

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cooperspencer/gickup/types"
)

func repoPayload(owner, name string, opts ...func(map[string]interface{})) map[string]interface{} {
	m := map[string]interface{}{
		"full_name":      owner + "/" + name,
		"owner":          owner,
		"name":           name,
		"description":    "desc-" + name,
		"private":        false,
		"default_branch": "main",
		"lfs":            false,
		"mirror":         false,
		"owner_org":      false,
		"ssh_url":        fmt.Sprintf("ssh://frg.example:23231/%s/%s.git", owner, name),
		"http_url":       fmt.Sprintf("http://frg.example:23232/%s/%s.git", owner, name),
		"has_wiki":       false,
		"created_at":     time.Now().UTC().Format(time.RFC3339),
		"updated_at":     time.Now().UTC().Format(time.RFC3339),
	}
	for _, fn := range opts {
		fn(m)
	}
	return m
}

func writeJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("encode json: %v", err)
	}
}

func TestGetAuthenticatedUserAndOrgs(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/user", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer fgp_secret" {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		writeJSON(t, w, map[string]interface{}{"name": "alice"})
	})
	mux.HandleFunc("GET /api/v1/user/orgs", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, []map[string]interface{}{
			{"name": "acme", "org": true, "role": "owner"},
			{"name": "skipped-org", "org": true, "role": "member"},
		})
	})
	mux.HandleFunc("GET /api/v1/repos", func(w http.ResponseWriter, r *http.Request) {
		owner := r.URL.Query().Get("owner")
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page > 1 {
			writeJSON(t, w, []map[string]interface{}{})
			return
		}
		switch owner {
		case "alice":
			writeJSON(t, w, []map[string]interface{}{
				repoPayload("alice", "alpha", func(m map[string]interface{}) {
					m["private"] = true
					m["has_wiki"] = true
					m["wiki_http_url"] = "http://frg.example:23232/alice/alpha.wiki.git"
					m["wiki_ssh_url"] = "ssh://frg.example:23231/alice/alpha.wiki.git"
				}),
				repoPayload("alice", "forked", func(m map[string]interface{}) {
					m["fork_of"] = "upstream/forked"
				}),
				repoPayload("alice", "stale", func(m map[string]interface{}) {
					m["updated_at"] = time.Now().AddDate(-2, 0, 0).UTC().Format(time.RFC3339)
				}),
			})
		case "acme":
			writeJSON(t, w, []map[string]interface{}{
				repoPayload("acme", "api", func(m map[string]interface{}) {
					m["owner_org"] = true
				}),
			})
		default:
			writeJSON(t, w, []map[string]interface{}{})
		}
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	conf := &types.Conf{
		Source: types.Source{
			FRG: []types.GenRepo{{
				URL:         srv.URL,
				Token:       "fgp_secret",
				ExcludeOrgs: []string{"skipped-org"},
				Wiki:        true,
				Filter: types.Filter{
					ExcludeForks:       true,
					LastActivityString: "1y",
				},
			}},
		},
	}

	repos, ran := Get(conf)
	if !ran {
		t.Fatal("expected frg adapter to run")
	}

	// Expect alice/alpha, alice/alpha.wiki, and acme/api (forked and stale filtered out).
	if len(repos) != 3 {
		t.Fatalf("expected 3 repos, got %d: %#v", len(repos), repos)
	}

	if repos[0].Name != "alpha" || repos[0].Owner != "alice" || !repos[0].Private || !repos[0].NoTokenUser {
		t.Fatalf("unexpected first repo: %#v", repos[0])
	}
	if repos[1].Name != "alpha.wiki" || repos[1].URL != "http://frg.example:23232/alice/alpha.wiki.git" {
		t.Fatalf("unexpected wiki repo: %#v", repos[1])
	}
	if repos[2].Name != "api" || repos[2].Owner != "acme" {
		t.Fatalf("unexpected org repo: %#v", repos[2])
	}
}

func TestGetAnonymousPublicReposAndOrgFilters(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/repos", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("owner") != "" {
			t.Errorf("expected no owner query param, got %q", r.URL.Query().Get("owner"))
		}
		writeJSON(t, w, []map[string]interface{}{
			repoPayload("alice", "pub"),
			repoPayload("acme", "public-org-repo", func(m map[string]interface{}) {
				m["owner_org"] = true
			}),
			repoPayload("otherorg", "dropped-org-repo", func(m map[string]interface{}) {
				m["owner_org"] = true
			}),
		})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	conf := &types.Conf{
		Source: types.Source{
			FRG: []types.GenRepo{{
				URL:         srv.URL,
				IncludeOrgs: []string{"acme"},
			}},
		},
	}

	repos, ran := Get(conf)
	if !ran {
		t.Fatal("expected frg adapter to run")
	}
	if len(repos) != 2 {
		t.Fatalf("expected 2 repos, got %d: %#v", len(repos), repos)
	}
	if repos[0].Name != "pub" || repos[1].Name != "public-org-repo" {
		t.Fatalf("unexpected repos: %#v", repos)
	}
}

func TestGetUserIncludeExcludeAndIssues(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/repos", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("owner"); got != "bob" {
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			return
		}
		writeJSON(t, w, []map[string]interface{}{
			repoPayload("bob", "keep"),
			repoPayload("bob", "drop"),
		})
	})
	mux.HandleFunc("GET /api/v1/repos/bob/keep/issues", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") != "all" {
			t.Errorf("expected state=all, got %q", r.URL.Query().Get("state"))
		}
		writeJSON(t, w, []map[string]interface{}{
			{
				"number":   1,
				"title":    "First issue",
				"body":     "details",
				"state":    "open",
				"author":   "bob",
				"labels":   []string{"bug"},
				"comments": 1,
			},
			{
				"number":   2,
				"title":    "Closed issue",
				"body":     "done",
				"state":    "closed",
				"author":   "alice",
				"labels":   []string{},
				"comments": 0,
			},
		})
	})
	mux.HandleFunc("GET /api/v1/repos/bob/keep/issues/1/comments", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, []map[string]interface{}{
			{"id": 10, "author": "alice", "body": "confirmed"},
		})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	conf := &types.Conf{
		Source: types.Source{
			FRG: []types.GenRepo{{
				URL:     srv.URL,
				User:    "bob",
				Include: []string{"keep"},
				Exclude: []string{"drop"},
				Issues:  true,
			}},
		},
	}

	repos, ran := Get(conf)
	if !ran {
		t.Fatal("expected frg adapter to run")
	}
	if len(repos) != 1 || repos[0].Name != "keep" {
		t.Fatalf("unexpected repos: %#v", repos)
	}
	if len(repos[0].Issues) != 2 {
		t.Fatalf("expected 2 issues, got %d", len(repos[0].Issues))
	}

	first, ok := repos[0].Issues["1"].(Issue)
	if !ok {
		t.Fatalf("expected Issue type, got %T", repos[0].Issues["1"])
	}
	if first.Title != "First issue" || len(first.CommentList) != 1 || first.CommentList[0].Body != "confirmed" {
		t.Fatalf("unexpected first issue: %#v", first)
	}
}

func TestGetIssuesForbiddenDoesNotRetry(t *testing.T) {
	t.Parallel()

	calls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/repos", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, []map[string]interface{}{repoPayload("bob", "repo")})
	})
	mux.HandleFunc("GET /api/v1/repos/bob/repo/issues", func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusForbidden)
		writeJSON(t, w, map[string]string{"error": "this token lacks the issues:read scope"})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	conf := &types.Conf{
		Source: types.Source{
			FRG: []types.GenRepo{{
				URL:    srv.URL,
				User:   "bob",
				Issues: true,
			}},
		},
	}

	repos, _ := Get(conf)
	if len(repos) != 1 {
		t.Fatalf("expected 1 repo, got %d", len(repos))
	}
	if calls != 1 {
		t.Fatalf("expected 1 issues request on 403, got %d", calls)
	}
	if len(repos[0].Issues) != 0 {
		t.Fatalf("expected 0 issues on 403, got %d", len(repos[0].Issues))
	}
}

func TestGetPagination(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/repos", func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		switch page {
		case 1:
			batch := make([]map[string]interface{}, 0, pageLimit)
			for i := range pageLimit {
				batch = append(batch, repoPayload("alice", fmt.Sprintf("repo-%03d", i)))
			}
			writeJSON(t, w, batch)
		case 2:
			writeJSON(t, w, []map[string]interface{}{
				repoPayload("alice", "repo-last"),
			})
		default:
			writeJSON(t, w, []map[string]interface{}{})
		}
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	conf := &types.Conf{
		Source: types.Source{
			FRG: []types.GenRepo{{URL: srv.URL, User: "alice"}},
		},
	}

	repos, _ := Get(conf)
	if len(repos) != pageLimit+1 {
		t.Fatalf("expected %d repos across 2 pages, got %d", pageLimit+1, len(repos))
	}
}

func TestGetSkipsMissingURL(t *testing.T) {
	t.Parallel()

	conf := &types.Conf{Source: types.Source{FRG: []types.GenRepo{{}}}}
	repos, ran := Get(conf)
	if !ran {
		t.Fatal("expected adapter to run")
	}
	if len(repos) != 0 {
		t.Fatalf("expected no repos, got %d", len(repos))
	}
}

func TestBackupCreatesOrgAndPullMirror(t *testing.T) {
	t.Parallel()

	var (
		mu          sync.Mutex
		createdOrg  string
		createdRepo createRepoRequest
	)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/user", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]interface{}{"name": "admin"})
	})
	mux.HandleFunc("GET /api/v1/users/upstream-org", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		writeJSON(t, w, map[string]string{"error": "not found"})
	})
	mux.HandleFunc("POST /api/v1/orgs", func(w http.ResponseWriter, r *http.Request) {
		var req createOrgRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		createdOrg = req.Name
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		writeJSON(t, w, map[string]interface{}{"name": req.Name, "org": true})
	})
	mux.HandleFunc("GET /api/v1/repos/upstream-org/project", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		writeJSON(t, w, map[string]string{"error": "not found"})
	})
	mux.HandleFunc("POST /api/v1/repos", func(w http.ResponseWriter, r *http.Request) {
		var req createRepoRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		createdRepo = req
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		writeJSON(t, w, repoPayload(req.Owner, req.Name, func(m map[string]interface{}) {
			m["private"] = req.Private
			m["mirror"] = true
		}))
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	sourceRepo := types.Repo{
		Name:        "project",
		Owner:       "upstream-org",
		URL:         "https://github.com/upstream-org/project.git",
		Description: "my project",
		Token:       "ghp_src",
		NoTokenUser: true,
		Private:     false,
	}
	dest := types.GenRepo{
		URL:       srv.URL,
		Token:     "fgp_dest",
		CreateOrg: true,
		Mirror: types.Mirror{
			MirrorInterval: "2h",
		},
		Visibility: types.Visibility{
			Repositories: "private",
		},
	}

	if !Backup(sourceRepo, dest, false) {
		t.Fatal("expected Backup to succeed")
	}

	mu.Lock()
	defer mu.Unlock()
	if createdOrg != "upstream-org" {
		t.Fatalf("expected org upstream-org to be created, got %q", createdOrg)
	}
	if createdRepo.Owner != "upstream-org" || createdRepo.Name != "project" || !createdRepo.Private {
		t.Fatalf("unexpected created repo request: %#v", createdRepo)
	}
	if createdRepo.Mirror == nil {
		t.Fatal("expected mirror request payload")
	}
	if createdRepo.Mirror.URL != sourceRepo.URL || createdRepo.Mirror.Username != "x-access-token" || createdRepo.Mirror.Password != "ghp_src" || createdRepo.Mirror.Interval != "2h" {
		t.Fatalf("unexpected mirror payload: %#v", createdRepo.Mirror)
	}
}

func TestBackupDryRunDoesNotMutate(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/user", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]interface{}{"name": "admin"})
	})
	mux.HandleFunc("GET /api/v1/users/neworg", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		writeJSON(t, w, map[string]string{"error": "not found"})
	})
	mux.HandleFunc("POST /api/v1/orgs", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("dry run must not create org")
		w.WriteHeader(http.StatusInternalServerError)
	})
	mux.HandleFunc("POST /api/v1/repos", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("dry run must not create repo")
		w.WriteHeader(http.StatusInternalServerError)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	if !Backup(types.Repo{Name: "proj", Owner: "neworg"}, types.GenRepo{URL: srv.URL, Token: "tok", CreateOrg: true}, true) {
		t.Fatal("expected dry run Backup to return true")
	}
}

func TestBackupSyncsExistingPullMirrorAndUpdatesInterval(t *testing.T) {
	t.Parallel()

	t.Run("syncs when interval unchanged", func(t *testing.T) {
		t.Parallel()
		synced := false
		patched := false

		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/v1/user", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(t, w, map[string]interface{}{"name": "alice"})
		})
		mux.HandleFunc("GET /api/v1/repos/alice/app", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(t, w, repoPayload("alice", "app", func(m map[string]interface{}) {
				m["mirror"] = true
			}))
		})
		mux.HandleFunc("GET /api/v1/repos/alice/app/mirrors", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(t, w, []map[string]interface{}{
				{"id": 7, "direction": "pull", "url": "https://example.com/a/app.git", "interval": "8h"},
			})
		})
		mux.HandleFunc("PATCH /api/v1/repos/alice/app/mirrors/7", func(w http.ResponseWriter, _ *http.Request) {
			patched = true
			w.WriteHeader(http.StatusOK)
		})
		mux.HandleFunc("POST /api/v1/repos/alice/app/mirrors/7/sync", func(w http.ResponseWriter, _ *http.Request) {
			synced = true
			w.WriteHeader(http.StatusAccepted)
		})

		srv := httptest.NewServer(mux)
		defer srv.Close()

		dest := types.GenRepo{URL: srv.URL, Token: "tok", Mirror: types.Mirror{MirrorInterval: "8h0m0s"}}
		if !Backup(types.Repo{Name: "app", Owner: "alice"}, dest, false) {
			t.Fatal("expected Backup sync to succeed")
		}
		if patched {
			t.Fatal("expected equivalent intervals 8h0m0s and 8h not to trigger PATCH")
		}
		if !synced {
			t.Fatal("expected pull mirror sync endpoint to be called")
		}
	})

	t.Run("patches when interval changed", func(t *testing.T) {
		t.Parallel()
		patchedInterval := ""

		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/v1/user", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(t, w, map[string]interface{}{"name": "alice"})
		})
		mux.HandleFunc("GET /api/v1/repos/alice/app", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(t, w, repoPayload("alice", "app", func(m map[string]interface{}) {
				m["mirror"] = true
			}))
		})
		mux.HandleFunc("GET /api/v1/repos/alice/app/mirrors", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(t, w, []map[string]interface{}{
				{"id": 9, "direction": "pull", "url": "https://example.com/a/app.git", "interval": "8h"},
			})
		})
		mux.HandleFunc("PATCH /api/v1/repos/alice/app/mirrors/9", func(w http.ResponseWriter, r *http.Request) {
			var req patchMirrorRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			patchedInterval = req.Interval
			writeJSON(t, w, map[string]interface{}{"id": 9, "direction": "pull", "interval": req.Interval})
		})

		srv := httptest.NewServer(mux)
		defer srv.Close()

		dest := types.GenRepo{URL: srv.URL, Token: "tok", Mirror: types.Mirror{MirrorInterval: "1d"}}
		if !Backup(types.Repo{Name: "app", Owner: "alice"}, dest, false) {
			t.Fatal("expected Backup interval update to succeed")
		}
		if patchedInterval != "1d" {
			t.Fatalf("expected patched interval 1d, got %q", patchedInterval)
		}
	})
}

func TestGetOrCreateRepoModes(t *testing.T) {
	t.Parallel()

	t.Run("creates repo with lfs and returns http url", func(t *testing.T) {
		t.Parallel()
		var gotCreate createRepoRequest

		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/v1/user", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(t, w, map[string]interface{}{"name": "alice"})
		})
		mux.HandleFunc("GET /api/v1/repos/alice/media", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			writeJSON(t, w, map[string]string{"error": "not found"})
		})
		mux.HandleFunc("POST /api/v1/repos", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&gotCreate)
			w.WriteHeader(http.StatusCreated)
			writeJSON(t, w, repoPayload("alice", "media", func(m map[string]interface{}) {
				m["lfs"] = gotCreate.LFS
				m["private"] = gotCreate.Private
			}))
		})

		srv := httptest.NewServer(mux)
		defer srv.Close()

		dest := types.GenRepo{
			URL:        srv.URL,
			Token:      "tok",
			LFS:        true,
			Visibility: types.Visibility{Repositories: "private"},
		}
		pushURL, err := GetOrCreate(dest, types.Repo{Name: "media", Description: "assets"})
		if err != nil {
			t.Fatalf("GetOrCreate() error = %v", err)
		}
		if pushURL != "http://frg.example:23232/alice/media.git" {
			t.Fatalf("unexpected push url: %q", pushURL)
		}
		if !gotCreate.LFS || !gotCreate.Private || gotCreate.Mirror != nil {
			t.Fatalf("unexpected create payload: %#v", gotCreate)
		}
	})

	t.Run("enables lfs on existing repo and returns ssh url", func(t *testing.T) {
		t.Parallel()
		patchedLFS := false

		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/v1/user", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(t, w, map[string]interface{}{"name": "alice"})
		})
		mux.HandleFunc("GET /api/v1/repos/alice/media", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(t, w, repoPayload("alice", "media"))
		})
		mux.HandleFunc("PATCH /api/v1/repos/alice/media", func(w http.ResponseWriter, r *http.Request) {
			var req patchRepoRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.LFS != nil && *req.LFS {
				patchedLFS = true
			}
			writeJSON(t, w, repoPayload("alice", "media", func(m map[string]interface{}) {
				m["lfs"] = true
			}))
		})

		srv := httptest.NewServer(mux)
		defer srv.Close()

		dest := types.GenRepo{URL: srv.URL, Token: "tok", LFS: true, SSH: true}
		pushURL, err := GetOrCreate(dest, types.Repo{Name: "media"})
		if err != nil {
			t.Fatalf("GetOrCreate() error = %v", err)
		}
		if !patchedLFS {
			t.Fatal("expected PATCH to enable LFS on existing repository")
		}
		if pushURL != "ssh://frg.example:23231/alice/media.git" {
			t.Fatalf("unexpected ssh push url: %q", pushURL)
		}
	})

	t.Run("missing url returns error", func(t *testing.T) {
		t.Parallel()
		if _, err := GetOrCreate(types.GenRepo{}, types.Repo{Name: "x"}); err == nil || !strings.Contains(err.Error(), "no url") {
			t.Fatalf("expected missing url error, got %v", err)
		}
	})
}
