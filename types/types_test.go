package types

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestConfCronMissing(t *testing.T) {
	t.Parallel()

	conf := Conf{Cron: ""}

	if !conf.MissingCronSpec() {
		t.Error("Conf passed empty cron spec doesn't think that it's missing")
	}
}

func TestParseValidCron(t *testing.T) {
	t.Parallel()

	conf := Conf{Cron: "0 0 * * *"}

	if !conf.HasValidCronSpec() {
		t.Error("Valid cron spec parsed invalidly")
	}
}

func TestParseInvalidCron(t *testing.T) {
	t.Parallel()

	conf := Conf{Cron: "redshirt"}

	if conf.HasValidCronSpec() {
		t.Error("Invalid cron spec parsed validly")
	}
}

func TestDestinationCount(t *testing.T) {
	t.Parallel()

	dest := Destination{
		Gitlab:    []GenRepo{{}, {}},
		Local:     []Local{{}},
		Github:    []GenRepo{{}},
		Gitea:     []GenRepo{{}},
		Gitee:     []GenRepo{{}},
		Gogs:      []GenRepo{{}},
		OneDev:    []GenRepo{{}},
		Sourcehut: []GenRepo{{}},
		FRG:       []GenRepo{{}},
		S3:        []S3Repo{{}},
		AzureBlob: []AzureBlob{{}},
	}

	if got, want := dest.Count(), 12; got != want {
		t.Fatalf("count = %d, want %d", got, want)
	}
}

func TestSourceCount(t *testing.T) {
	t.Parallel()

	source := Source{
		Gogs:      []GenRepo{{}},
		Gitlab:    []GenRepo{{}},
		Github:    []GenRepo{{}, {}},
		Gitea:     []GenRepo{{}},
		Gitee:     []GenRepo{{}},
		BitBucket: []GenRepo{{}},
		OneDev:    []GenRepo{{}},
		Sourcehut: []GenRepo{{}},
		FRG:       []GenRepo{{}},
		Any:       []GenRepo{{}},
	}

	if got, want := source.Count(), 11; got != want {
		t.Fatalf("count = %d, want %d", got, want)
	}
}

func TestPushConfigResolveToken(t *testing.T) {
	t.Setenv("PUSH_PASSWORD", "password")
	t.Setenv("PUSH_TOKEN", "token")

	config := PushConfig{Password: "PUSH_PASSWORD", Token: "PUSH_TOKEN"}
	config.ResolveToken()

	if config.Password != "password" {
		t.Fatalf("password = %q, want resolved env value", config.Password)
	}

	if config.Token != "token" {
		t.Fatalf("token = %q, want resolved env value", config.Token)
	}
}

func TestResolveFallsBackToLiteral(t *testing.T) {
	t.Parallel()

	if got := resolve("literal"); got != "literal" {
		t.Fatalf("resolve() = %q, want literal", got)
	}
}

func TestCheckAllValuesOrNone(t *testing.T) {
	t.Parallel()

	if !CheckAllValuesOrNone("prometheus", map[string]string{"listenaddr": ":8080", "endpoint": "/metrics"}) {
		t.Fatal("expected all populated values to pass")
	}

	if CheckAllValuesOrNone("prometheus", map[string]string{"listenaddr": ":8080", "endpoint": ""}) {
		t.Fatal("expected missing values to fail")
	}
}

func TestGetNextRunMissingCron(t *testing.T) {
	t.Parallel()

	conf := Conf{}

	if _, err := conf.GetNextRun(); err == nil {
		t.Fatal("expected error for missing cron")
	}
}

func TestGetNextRunValidCron(t *testing.T) {
	t.Parallel()

	conf := Conf{Cron: "0 0 * * *"}

	next, err := conf.GetNextRun()
	if err != nil {
		t.Fatalf("GetNextRun() error = %v", err)
	}

	if next == nil {
		t.Fatal("expected next run time")
	}

	if next.Before(time.Now()) {
		t.Fatalf("expected next run in the future, got %v", next)
	}
}

func TestFilterParseDuration(t *testing.T) {
	t.Parallel()

	filter := Filter{LastActivityString: "1d2h30m"}

	if err := filter.ParseDuration(); err != nil {
		t.Fatalf("ParseDuration() error = %v", err)
	}

	want := 26*time.Hour + 30*time.Minute
	if diff := filter.LastActivityDuration - want; diff < -time.Minute || diff > time.Minute {
		t.Fatalf("duration = %v, want about %v", filter.LastActivityDuration, want)
	}
}

func TestFilterParseDurationInvalid(t *testing.T) {
	t.Parallel()

	filter := Filter{LastActivityString: "nonsense"}

	if err := filter.ParseDuration(); err == nil {
		t.Fatal("expected invalid duration error")
	}
}

func TestResolveTokenPrefersEnvironment(t *testing.T) {
	t.Setenv("GENERIC_TOKEN", "resolved-token")

	got, err := resolveToken("GENERIC_TOKEN", "")
	if err != nil {
		t.Fatalf("resolveToken() error = %v", err)
	}

	if got != "resolved-token" {
		t.Fatalf("resolveToken() = %q, want env value", got)
	}
}

func TestResolveTokenReadsFromFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "token.txt")
	if err := os.WriteFile(path, []byte("file-token\n"), 0o644); err != nil {
		t.Fatalf("write token file: %v", err)
	}

	got, err := resolveToken("", path)
	if err != nil {
		t.Fatalf("resolveToken() error = %v", err)
	}

	if got != "file-token" {
		t.Fatalf("resolveToken() = %q, want file-token", got)
	}

	crlfPath := filepath.Join(t.TempDir(), "crlf.txt")
	if err := os.WriteFile(crlfPath, []byte("file-token\r\n"), 0o644); err != nil {
		t.Fatalf("write crlf token file: %v", err)
	}
	got, err = resolveToken("", crlfPath)
	if err != nil {
		t.Fatalf("resolveToken(crlf) error = %v", err)
	}
	if got != "file-token" {
		t.Fatalf("resolveToken(crlf) = %q, want file-token", got)
	}
}

func TestResolveTokenWithNoSource(t *testing.T) {
	t.Parallel()

	got, err := resolveToken("", "")
	if err != nil {
		t.Fatalf("resolveToken() error = %v", err)
	}

	if got != "" {
		t.Fatalf("resolveToken() = %q, want empty string", got)
	}
}

func TestGenRepoGetTokenFromEnvironment(t *testing.T) {
	t.Setenv("REPO_TOKEN", "repo-secret")

	if got := (GenRepo{Token: "REPO_TOKEN"}).GetToken(); got != "repo-secret" {
		t.Fatalf("GetToken() = %q, want env value", got)
	}
}

func TestGetHost(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"https://example.com/org/repo":                           "example.com",
		"http://example.com/org/repo":                            "example.com",
		"ssh://alice%40example.com@git.example.com/org/repo.git": "git.example.com",
		"ssh://git@example.com:2222/org/repo.git":                "example.com",
		"git@example.com:org/repo.git":                           "example.com",
		"example.com/org/repo":                                   "example.com",
	}

	for input, want := range tests {
		if got := GetHost(input); got != want {
			t.Fatalf("GetHost(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestSiteGetValuesSSHURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		wantUser string
		wantURL  string
		wantPort int
	}{
		{
			name:     "with user and port",
			input:    "ssh://git@example.com:2222/org/repo.git",
			wantUser: "git",
			wantURL:  "example.com",
			wantPort: 2222,
		},
		{
			name:     "without user with custom port (frg style)",
			input:    "ssh://example.com:23231/org/repo.git",
			wantUser: "git",
			wantURL:  "example.com",
			wantPort: 23231,
		},
		{
			name:     "without user or port",
			input:    "ssh://example.com/org/repo.git",
			wantUser: "git",
			wantURL:  "example.com",
			wantPort: 22,
		},
		{
			name:     "ipv6 with port",
			input:    "ssh://[::1]:23231/org/repo.git",
			wantUser: "git",
			wantURL:  "::1",
			wantPort: 23231,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var site Site
			if err := site.GetValues(tc.input); err != nil {
				t.Fatalf("GetValues(%q) error = %v", tc.input, err)
			}
			if site.User != tc.wantUser || site.URL != tc.wantURL || site.Port != tc.wantPort {
				t.Fatalf("GetValues(%q) = %+v, want user=%q url=%q port=%d", tc.input, site, tc.wantUser, tc.wantURL, tc.wantPort)
			}
		})
	}
}

func TestHasAppAuthReturnsTrueWhenAllFieldsSet(t *testing.T) {
	t.Parallel()

	repo := GenRepo{
		AppID:             12345,
		AppInstallationID: 67890,
		AppPrivateKeyFile: "/path/to/key.pem",
	}

	if !repo.HasAppAuth() {
		t.Fatal("expected HasAppAuth() = true when all fields are set")
	}
}

func TestHasAppAuthReturnsFalseWhenAppIDMissing(t *testing.T) {
	t.Parallel()

	repo := GenRepo{
		AppID:             0,
		AppInstallationID: 67890,
		AppPrivateKeyFile: "/path/to/key.pem",
	}

	if repo.HasAppAuth() {
		t.Fatal("expected HasAppAuth() = false when AppID is zero")
	}
}

func TestHasAppAuthReturnsFalseWhenInstallationIDMissing(t *testing.T) {
	t.Parallel()

	repo := GenRepo{
		AppID:             12345,
		AppInstallationID: 0,
		AppPrivateKeyFile: "/path/to/key.pem",
	}

	if repo.HasAppAuth() {
		t.Fatal("expected HasAppAuth() = false when AppInstallationID is zero")
	}
}

func TestHasAppAuthReturnsFalseWhenPrivateKeyFileMissing(t *testing.T) {
	t.Parallel()

	repo := GenRepo{
		AppID:             12345,
		AppInstallationID: 67890,
		AppPrivateKeyFile: "",
	}

	if repo.HasAppAuth() {
		t.Fatal("expected HasAppAuth() = false when AppPrivateKeyFile is empty")
	}
}

func TestHasAppAuthReturnsFalseForEmptyRepo(t *testing.T) {
	t.Parallel()

	if (GenRepo{}).HasAppAuth() {
		t.Fatal("expected HasAppAuth() = false for zero-value GenRepo")
	}
}

func TestSiteGetValuesScpStyle(t *testing.T) {
	t.Parallel()

	var site Site

	if err := site.GetValues("git@example.com:org/repo.git"); err != nil {
		t.Fatalf("GetValues() error = %v", err)
	}

	if site.User != "git" || site.URL != "example.com" || site.Port != 22 {
		t.Fatalf("unexpected site values: %+v", site)
	}
}

func TestSiteGetValuesMalformedURLReturnsError(t *testing.T) {
	t.Parallel()

	for _, rawURL := range []string{
		"https://github.com/org/repo.git",
		"no-at-sign",
		"@example.com:org/repo.git",
		"git@:org/repo.git",
	} {
		var site Site
		if err := site.GetValues(rawURL); err == nil {
			t.Fatalf("GetValues(%q) error = nil, want error", rawURL)
		}
	}
}

func TestGetMap(t *testing.T) {
	t.Parallel()

	got := GetMap([]string{"repo-a", "repo-b"})
	if !got["repo-a"] || !got["repo-b"] || len(got) != 2 {
		t.Fatalf("unexpected map contents: %#v", got)
	}
}

func TestS3RepoGetKey(t *testing.T) {
	t.Setenv("S3_KEY", "resolved-s3-key")

	if got, err := (S3Repo{}).GetKey(""); err == nil || got != "" {
		t.Fatalf("expected empty key error, got value=%q err=%v", got, err)
	}

	if got, err := (S3Repo{}).GetKey("S3_KEY"); err != nil || got != "resolved-s3-key" {
		t.Fatalf("GetKey() = %q, %v, want env value", got, err)
	}

	if got, err := (S3Repo{}).GetKey("literal-key"); err != nil || got != "literal-key" {
		t.Fatalf("GetKey() = %q, %v, want literal-key", got, err)
	}
}

func TestResolveTokenPreservesLiteralToken(t *testing.T) {
	t.Parallel()

	got, err := resolveToken("literal-token", "")
	if err != nil {
		t.Fatalf("resolveToken() error = %v", err)
	}

	if got != "literal-token" {
		t.Fatalf("resolveToken() = %q, want literal-token", got)
	}
}

func TestResolveTrimsNothingFromLiteral(t *testing.T) {
	t.Parallel()

	if got := resolve("already-set"); !strings.EqualFold(got, "already-set") {
		t.Fatalf("resolve() = %q, want already-set", got)
	}
}

func TestS3RepoUseStaticCredsDefaultFalse(t *testing.T) {
	t.Parallel()

	var s3 S3Repo
	if s3.UseStaticCreds {
		t.Fatal("expected UseStaticCreds to be false by default (Go zero value)")
	}
}

func TestS3RepoUseStaticCredsExplicitTrue(t *testing.T) {
	t.Parallel()

	s3 := S3Repo{UseStaticCreds: true}
	if !s3.UseStaticCreds {
		t.Fatal("expected UseStaticCreds to be true when explicitly set")
	}
}

func TestStatRemoteWithGitSupportsSHA256Wiki(t *testing.T) {
	t.Parallel()

	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), gitPath, args...)
		cmd.Dir = dir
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

	root := t.TempDir()
	baseURL := "file://" + filepath.Join(root, "repo.git")
	wikiDir := filepath.Join(root, "repo.wiki.git")

	// Missing wiki returns false.
	if StatRemoteWithGit(baseURL, "", "", GenRepo{}, true) {
		t.Fatal("StatRemoteWithGit() = true for missing wiki, want false")
	}

	// Empty SHA-256 wiki returns false.
	runGit("", "init", "--bare", "--object-format=sha256", "-q", wikiDir)
	if StatRemoteWithGit(baseURL, "", "", GenRepo{}, true) {
		t.Fatal("StatRemoteWithGit() = true for empty SHA-256 wiki, want false")
	}

	// Populated SHA-256 wiki returns true.
	work := filepath.Join(root, "work")
	runGit("", "init", "--object-format=sha256", "-q", work)
	if err := os.WriteFile(filepath.Join(work, "Home.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(work, "add", ".")
	runGit(work, "commit", "-q", "-m", "wiki")
	runGit(work, "push", "-q", wikiDir, "HEAD:refs/heads/main")

	if !StatRemoteWithGit(baseURL, "", "", GenRepo{}, true) {
		t.Fatal("StatRemoteWithGit() = false for populated SHA-256 wiki, want true")
	}
}

func TestStatRemoteWithTokenUser(t *testing.T) {
	t.Parallel()

	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	execPathOut, err := exec.CommandContext(context.Background(), gitPath, "--exec-path").Output()
	if err != nil {
		t.Fatalf("git --exec-path: %v", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(execPathOut)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skipf("git-http-backend not available: %v", err)
	}

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), gitPath, args...)
		cmd.Dir = dir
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

	repoRoot := t.TempDir()
	wikiDir := filepath.Join(repoRoot, "alice", "demo.wiki.git")
	if err := os.MkdirAll(filepath.Dir(wikiDir), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit("", "init", "--bare", "-q", wikiDir)
	runGit("", "-C", wikiDir, "symbolic-ref", "HEAD", "refs/heads/main")
	work := t.TempDir()
	runGit(work, "init", "-q")
	if err := os.WriteFile(filepath.Join(work, "Home.md"), []byte("wiki\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(work, "add", ".")
	runGit(work, "commit", "-q", "-m", "init")
	runGit(work, "push", "-q", wikiDir, "HEAD:refs/heads/main")

	testCtx := t.Context()

	var mu sync.Mutex
	var lastUser string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if ok {
			mu.Lock()
			lastUser = user
			mu.Unlock()
		}
		if !ok || user != "alice" || pass != "tok123" {
			w.Header().Set("WWW-Authenticate", `Basic realm="Gitea"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if err := serveGitHTTPBackend(testCtx, w, r, gitPath, repoRoot); err != nil {
			t.Errorf("serve git-http-backend: %v", err)
		}
	}))
	defer srv.Close()

	baseURL := srv.URL + "/alice/demo.git"

	for _, useGit := range []bool{false, true} {
		// Default StatRemoteWithGit keeps sending x-access-token (for GitHub compatibility).
		if StatRemoteWithGit(baseURL, "", "tok123", GenRepo{}, useGit) {
			t.Fatalf("StatRemoteWithGit(useGit=%v) = true against strict Gitea server, want false", useGit)
		}
		mu.Lock()
		gotDefault := lastUser
		mu.Unlock()
		if gotDefault != "x-access-token" {
			t.Fatalf("StatRemoteWithGit(useGit=%v) username = %q, want x-access-token", useGit, gotDefault)
		}

		// StatRemoteWithTokenUser sends the specified token owner username.
		if !StatRemoteWithTokenUser(baseURL, "", "alice", "tok123", GenRepo{}, useGit) {
			t.Fatalf("StatRemoteWithTokenUser(useGit=%v) = false, want true", useGit)
		}
		mu.Lock()
		gotOwner := lastUser
		mu.Unlock()
		if gotOwner != "alice" {
			t.Fatalf("StatRemoteWithTokenUser(useGit=%v) username = %q, want alice", useGit, gotOwner)
		}
	}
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
