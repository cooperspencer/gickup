package gitea

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cooperspencer/gickup/local"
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

func newTestGitHTTPHandler(t *testing.T, repoRoot, wantUser, wantPass string) (http.Handler, *[]string, *sync.Mutex) {
	t.Helper()

	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}

	execPathCmd := exec.CommandContext(context.Background(), gitPath, "--exec-path")
	execPathOut, err := execPathCmd.Output()
	if err != nil {
		t.Fatalf("git --exec-path: %v", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(execPathOut)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skipf("git-http-backend not available: %v", err)
	}

	testCtx := t.Context()

	var mu sync.Mutex
	var seenUsers []string

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if ok {
			mu.Lock()
			seenUsers = append(seenUsers, user)
			mu.Unlock()
		}
		if !ok || user != wantUser || pass != wantPass {
			w.Header().Set("WWW-Authenticate", `Basic realm="Gitea"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		if err := serveGitHTTPBackend(testCtx, w, r, gitPath, repoRoot); err != nil {
			t.Errorf("serve git-http-backend: %v", err)
		}
	})

	return handler, &seenUsers, &mu
}

func serveGitHTTPBackend(ctx context.Context, w http.ResponseWriter, r *http.Request, gitPath, repoRoot string) error {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "failed to read request body", http.StatusInternalServerError)
		return err
	}

	cmd := exec.CommandContext(ctx, gitPath, "http-backend")
	env := append(os.Environ(),
		"GIT_PROJECT_ROOT="+repoRoot,
		"GIT_HTTP_EXPORT_ALL=1",
		"REQUEST_METHOD="+r.Method,
		"PATH_INFO="+r.URL.Path,
		"QUERY_STRING="+r.URL.RawQuery,
		"CONTENT_TYPE="+r.Header.Get("Content-Type"),
		"CONTENT_LENGTH="+strconv.Itoa(len(body)),
	)
	if proto := r.Header.Get("Git-Protocol"); proto != "" {
		env = append(env, "HTTP_GIT_PROTOCOL="+proto)
	}
	if enc := r.Header.Get("Content-Encoding"); enc != "" {
		env = append(env, "HTTP_CONTENT_ENCODING="+enc)
	}
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(body)

	out, err := cmd.Output()
	if err != nil {
		http.Error(w, "git-http-backend failed", http.StatusInternalServerError)
		return err
	}

	br := bufio.NewReader(bytes.NewReader(out))
	hdr, err := textproto.NewReader(br).ReadMIMEHeader()
	if err != nil && !errors.Is(err, io.EOF) {
		http.Error(w, "invalid cgi headers", http.StatusInternalServerError)
		return err
	}

	statusCode := http.StatusOK
	if statusVal := hdr.Get("Status"); statusVal != "" {
		codeStr, _, _ := strings.Cut(statusVal, " ")
		if code, parseErr := strconv.Atoi(codeStr); parseErr == nil {
			statusCode = code
		}
		hdr.Del("Status")
	}

	for key, vals := range hdr {
		for _, val := range vals {
			w.Header().Add(key, val)
		}
	}
	w.WriteHeader(statusCode)
	_, err = io.Copy(w, br)
	return err
}

func initTestBareRepo(t *testing.T, dir string) {
	t.Helper()

	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}

	runGit := func(workDir string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), gitPath, args...)
		cmd.Dir = workDir
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_GLOBAL="+os.DevNull,
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit("", "init", "--bare", "-q", dir)
	runGit("", "-C", dir, "symbolic-ref", "HEAD", "refs/heads/main")

	work := t.TempDir()
	runGit(work, "init", "-q")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(work, "add", ".")
	runGit(work, "commit", "-q", "-m", "init")
	runGit(work, "push", "-q", dir, "HEAD:refs/heads/main")
}

func TestGetTokenOnlyHTTPSCloneWikiAndTempClone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell script for fake git-lfs")
	}

	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	const (
		ownerUser = "alice"
		apiVal    = "gitea-pat-445"
	)

	repoRoot := t.TempDir()
	initTestBareRepo(t, filepath.Join(repoRoot, "alice", "demo.git"))
	initTestBareRepo(t, filepath.Join(repoRoot, "alice", "demo.wiki.git"))
	initTestBareRepo(t, filepath.Join(repoRoot, "team-org", "org-repo.git"))
	initTestBareRepo(t, filepath.Join(repoRoot, "team-org", "org-repo.wiki.git"))

	gitHandler, seenUsers, mu := newTestGitHTTPHandler(t, repoRoot, ownerUser, apiVal)

	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/version":
				if err := json.NewEncoder(w).Encode(map[string]string{"version": "1.22.0"}); err != nil {
					t.Errorf("encode version: %v", err)
				}
			case "/api/v1/user":
				if err := json.NewEncoder(w).Encode(map[string]any{"id": 1, "login": ownerUser}); err != nil {
					t.Errorf("encode user: %v", err)
				}
			case "/api/v1/users/alice/repos":
				if r.URL.Query().Get("page") == "1" || r.URL.Query().Get("page") == "" {
					if err := json.NewEncoder(w).Encode([]map[string]any{
						{
							"name":      "demo",
							"clone_url": server.URL + "/alice/demo.git",
							"ssh_url":   "git@example.com:alice/demo.git",
							"has_wiki":  true,
							"private":   true,
							"owner":     map[string]any{"login": ownerUser},
						},
					}); err != nil {
						t.Errorf("encode user repos: %v", err)
					}
				} else if err := json.NewEncoder(w).Encode([]map[string]any{}); err != nil {
					t.Errorf("encode empty user repos: %v", err)
				}
			case "/api/v1/users/alice/orgs":
				if r.URL.Query().Get("page") == "1" || r.URL.Query().Get("page") == "" {
					if err := json.NewEncoder(w).Encode([]map[string]any{
						{"id": 10, "username": "team-org"},
					}); err != nil {
						t.Errorf("encode orgs: %v", err)
					}
				} else if err := json.NewEncoder(w).Encode([]map[string]any{}); err != nil {
					t.Errorf("encode empty orgs: %v", err)
				}
			case "/api/v1/orgs/team-org/repos":
				if r.URL.Query().Get("page") == "1" || r.URL.Query().Get("page") == "" {
					if err := json.NewEncoder(w).Encode([]map[string]any{
						{
							"name":      "org-repo",
							"clone_url": server.URL + "/team-org/org-repo.git",
							"ssh_url":   "git@example.com:team-org/org-repo.git",
							"has_wiki":  true,
							"private":   true,
							"owner":     map[string]any{"login": "team-org"},
						},
					}); err != nil {
						t.Errorf("encode org repos: %v", err)
					}
				} else if err := json.NewEncoder(w).Encode([]map[string]any{}); err != nil {
					t.Errorf("encode empty org repos: %v", err)
				}
			default:
				http.NotFound(w, r)
			}
			return
		}

		gitHandler.ServeHTTP(w, r)
	}))
	defer server.Close()

	// Token-only configuration (ssh: false, no user, no username/password), with wiki enabled.
	repos, ran := Get(&types.Conf{
		GitCMD: true,
		Source: types.Source{
			Gitea: []types.GenRepo{{
				URL:   server.URL,
				Token: apiVal,
				Wiki:  true,
			}},
		},
	})
	if !ran {
		t.Fatal("expected ran = true")
	}

	gotNames := map[string]types.Repo{}
	for _, r := range repos {
		gotNames[r.Name] = r
		if r.NoTokenUser {
			t.Errorf("repo %q has NoTokenUser=true, want false so Gitea basic auth uses token owner", r.Name)
		}
		if r.Origin.User != ownerUser {
			t.Errorf("repo %q Origin.User = %q, want %q", r.Name, r.Origin.User, ownerUser)
		}
		if r.Token != apiVal {
			t.Errorf("repo %q Token mismatch", r.Name)
		}
	}

	for _, wantName := range []string{"demo", "demo.wiki", "org-repo", "org-repo.wiki"} {
		if _, ok := gotNames[wantName]; !ok {
			t.Fatalf("missing discovered repo %q; got %v", wantName, gotNames)
		}
	}

	// Verify TempCloneBare (go-git path) succeeds for both user repo and org repo.
	for _, name := range []string{"demo", "org-repo"} {
		if _, err := local.TempCloneBare(gotNames[name], filepath.Join(t.TempDir(), name+".git")); err != nil {
			t.Fatalf("TempCloneBare(%q) error = %v", name, err)
		}
	}

	// Verify TempCloneBareWithGit (git CLI + credential helper path) succeeds.
	if err := local.TempCloneBareWithGit(gotNames["demo"], filepath.Join(t.TempDir(), "demo-gitcmd.git")); err != nil {
		t.Fatalf("TempCloneBareWithGit(demo) error = %v", err)
	}

	// Verify wiki discovery also succeeds when GitCMD is false (go-git path).
	goGitRepos, goGitRan := Get(&types.Conf{
		GitCMD: false,
		Source: types.Source{
			Gitea: []types.GenRepo{{
				URL:   server.URL,
				Token: apiVal,
				Wiki:  true,
			}},
		},
	})
	if !goGitRan {
		t.Fatal("expected goGitRan = true")
	}
	foundGoGitWiki := false
	for _, r := range goGitRepos {
		if r.Name == "demo.wiki" {
			foundGoGitWiki = true
		}
	}
	if !foundGoGitWiki {
		t.Fatalf("expected demo.wiki via go-git StatRemote, got %+v", goGitRepos)
	}

	// Verify failed auth never leaks the raw token in returned errors.
	badRepo := gotNames["demo"]
	badRepo.Token = "invalid-val-should-not-leak"
	if err := local.TempCloneBareWithGit(badRepo, filepath.Join(t.TempDir(), "bad.git")); err == nil {
		t.Fatal("expected auth failure with wrong token")
	} else if strings.Contains(err.Error(), badRepo.Token) {
		t.Fatalf("token leaked into error message: %q", err.Error())
	}

	// Verify TempCloneBare with LFS=true (S3 LFS path) passes ownerUser to git clone and git lfs fetch.
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	lfsEnvLog := filepath.Join(t.TempDir(), "lfs.env")
	wrapperDir := t.TempDir()
	wrapperScript := "#!/bin/sh\n" +
		"if [ \"$1\" = \"lfs\" ]; then exit 0; fi\n" +
		"case \" $* \" in *\" lfs fetch \"*) printf '%s:%s\\n' \"$GICKUP_GIT_USERNAME\" \"$GICKUP_GIT_PASSWORD\" > '" + lfsEnvLog + "'; exit 0;; esac\n" +
		"exec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(wrapperDir, "git"), []byte(wrapperScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	lfsRepo := gotNames["demo"]
	lfsRepo.Origin.LFS = true
	if _, err := local.TempCloneBare(lfsRepo, filepath.Join(t.TempDir(), "demo-lfs.git")); err != nil {
		t.Fatalf("TempCloneBare(LFS) error = %v", err)
	}

	lfsCreds, err := os.ReadFile(lfsEnvLog)
	if err != nil {
		t.Fatalf("read lfs env log: %v", err)
	}
	if strings.TrimSpace(string(lfsCreds)) != ownerUser+":"+apiVal {
		t.Fatalf("git lfs fetch credentials = %q, want %q", strings.TrimSpace(string(lfsCreds)), ownerUser+":"+apiVal)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(*seenUsers) == 0 {
		t.Fatal("expected authenticated git HTTP requests")
	}
	for _, u := range *seenUsers {
		if u != ownerUser {
			t.Errorf("git HTTP request used username %q, want %q", u, ownerUser)
		}
	}
}

//nolint:paralleltest // Get mutates package-level logger.
func TestGetTokenWithDifferentTargetUserUsesTokenOwnerForCloneAuth(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/version":
			if err := json.NewEncoder(w).Encode(map[string]string{"version": "1.22.0"}); err != nil {
				t.Errorf("encode version: %v", err)
			}
		case "/api/v1/user":
			if err := json.NewEncoder(w).Encode(map[string]any{"id": 1, "login": "alice"}); err != nil {
				t.Errorf("encode self: %v", err)
			}
		case "/api/v1/users/bob/repos":
			if r.URL.Query().Get("page") == "1" || r.URL.Query().Get("page") == "" {
				if err := json.NewEncoder(w).Encode([]map[string]any{
					{
						"name":      "bobs-repo",
						"clone_url": "http://example.com/bob/bobs-repo.git",
						"ssh_url":   "git@example.com:bob/bobs-repo.git",
						"owner":     map[string]any{"login": "bob"},
					},
				}); err != nil {
					t.Errorf("encode bob repos: %v", err)
				}
			} else if err := json.NewEncoder(w).Encode([]map[string]any{}); err != nil {
				t.Errorf("encode empty bob repos: %v", err)
			}
		case "/api/v1/users/bob/orgs":
			if err := json.NewEncoder(w).Encode([]map[string]any{}); err != nil {
				t.Errorf("encode empty orgs: %v", err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	repos, ran := Get(&types.Conf{
		Source: types.Source{
			Gitea: []types.GenRepo{{
				URL:   server.URL,
				User:  "bob",
				Token: "tok",
			}},
		},
	})
	if !ran {
		t.Fatal("expected ran = true")
	}
	if len(repos) != 1 || repos[0].Name != "bobs-repo" {
		t.Fatalf("got repos %+v, want bobs-repo", repos)
	}
	if repos[0].NoTokenUser {
		t.Fatal("expected NoTokenUser=false")
	}
	if repos[0].Origin.User != "alice" {
		t.Fatalf("Origin.User = %q, want token owner %q", repos[0].Origin.User, "alice")
	}
	if repos[0].Owner != "bob" {
		t.Fatalf("Owner = %q, want %q", repos[0].Owner, "bob")
	}
}

//nolint:paralleltest // Get mutates package-level logger.
func TestGetScopedTokenFallsBackWhenGetMyUserInfoFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/version":
			if err := json.NewEncoder(w).Encode(map[string]string{"version": "1.22.0"}); err != nil {
				t.Errorf("encode version: %v", err)
			}
		case "/api/v1/user":
			w.WriteHeader(http.StatusForbidden)
			if err := json.NewEncoder(w).Encode(map[string]string{"message": "token lacks read:user"}); err != nil {
				t.Errorf("encode error: %v", err)
			}
		case "/api/v1/users/bob/repos":
			if r.URL.Query().Get("page") == "1" || r.URL.Query().Get("page") == "" {
				if err := json.NewEncoder(w).Encode([]map[string]any{
					{
						"name":      "scoped-repo",
						"clone_url": "http://example.com/bob/scoped-repo.git",
						"ssh_url":   "git@example.com:bob/scoped-repo.git",
						"owner":     map[string]any{"login": "bob"},
					},
				}); err != nil {
					t.Errorf("encode repos: %v", err)
				}
			} else if err := json.NewEncoder(w).Encode([]map[string]any{}); err != nil {
				t.Errorf("encode empty repos: %v", err)
			}
		case "/api/v1/users/bob/orgs":
			if err := json.NewEncoder(w).Encode([]map[string]any{}); err != nil {
				t.Errorf("encode empty orgs: %v", err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	repos, ran := Get(&types.Conf{
		Source: types.Source{
			Gitea: []types.GenRepo{{
				URL:      server.URL,
				User:     "bob",
				Username: "alice",
				Token:    "tok",
			}},
		},
	})
	if !ran {
		t.Fatal("expected ran = true")
	}
	if len(repos) != 1 || repos[0].Name != "scoped-repo" {
		t.Fatalf("got repos %+v, want scoped-repo", repos)
	}
	if repos[0].NoTokenUser {
		t.Fatal("expected NoTokenUser=false")
	}
	if repos[0].Origin.User != "alice" {
		t.Fatalf("Origin.User = %q, want fallback Username %q", repos[0].Origin.User, "alice")
	}
}
