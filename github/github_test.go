package github

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cooperspencer/gickup/types"
	"github.com/google/go-github/v74/github"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

func TestNewGithubClientUnauthenticated(t *testing.T) {
	t.Parallel()

	repo := types.GenRepo{} // no token, no app auth

	client, token, err := newGithubClient(context.Background(), repo)
	if err != nil {
		t.Fatalf("newGithubClient() error = %v", err)
	}

	if client == nil {
		t.Fatal("expected non-nil client")
	}

	if token != "" {
		t.Fatalf("expected empty token, got %q", token)
	}
}

func TestNewGithubClientWithToken(t *testing.T) {
	t.Setenv("GITHUB_TEST_TOKEN", "my-personal-token")

	repo := types.GenRepo{Token: "GITHUB_TEST_TOKEN"}

	client, token, err := newGithubClient(context.Background(), repo)
	if err != nil {
		t.Fatalf("newGithubClient() error = %v", err)
	}

	if client == nil {
		t.Fatal("expected non-nil client")
	}

	if token != "my-personal-token" {
		t.Fatalf("token = %q, want %q", token, "my-personal-token")
	}
}

func TestNewGithubClientAppAuthInvalidKeyFile(t *testing.T) {
	t.Parallel()

	// A file that exists but contains an invalid PEM key.
	keyFile := filepath.Join(t.TempDir(), "invalid.pem")
	if err := os.WriteFile(keyFile, []byte("not-a-valid-pem-key"), 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}

	repo := types.GenRepo{
		AppID:             1,
		AppInstallationID: 2,
		AppPrivateKeyFile: keyFile,
	}

	_, _, err := newGithubClient(context.Background(), repo)
	if err == nil {
		t.Fatal("expected error for invalid App private key file")
	}
}

func TestNewGithubClientAppAuthMissingKeyFile(t *testing.T) {
	t.Parallel()

	repo := types.GenRepo{
		AppID:             1,
		AppInstallationID: 2,
		AppPrivateKeyFile: "/nonexistent/path/key.pem",
	}

	_, _, err := newGithubClient(context.Background(), repo)
	if err == nil {
		t.Fatal("expected error when App private key file does not exist")
	}
}

//nolint:paralleltest // Replaces http.DefaultTransport and calls code with a package-level logger.
func TestGetOrCreateReturnsResolvedToken(t *testing.T) {
	const wantToken = "installation-token-for-test"
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey() error = %v", err)
	}
	keypath := filepath.Join(t.TempDir(), "app.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	if err := os.WriteFile(keypath, pemBytes, 0o600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(wantToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_DESTINATION_TEST_TOKEN", wantToken)

	for _, instance := range []struct {
		name, url, apiURL, cloneURL string
	}{
		{"github.com", "", "https://api.github.com", "https://github.com/example/repo.git"},
		{"enterprise-server", "https://github.example.com/", "https://github.example.com/api/v3", "https://github.example.com/example/repo.git"},
	} {
		for _, tc := range []struct {
			name, auth, failAt string
			create             bool
		}{
			{name: "app-existing", auth: "app"},
			{name: "app-create", auth: "app", create: true},
			{name: "pat-existing", auth: "pat"},
			{name: "pat-create", auth: "pat", create: true},
			{name: "environment-token", auth: "environment"},
			{name: "token-file", auth: "file"},
			{name: "token-error", auth: "app", failAt: "/app/installations/4242/access_tokens"},
			{name: "organization-error", auth: "app", failAt: "/orgs/example"},
			{name: "repository-error", auth: "app", failAt: "/repos/example/repo"},
			{name: "creation-error", auth: "app", create: true, failAt: "/orgs/example/repos"},
		} {
			t.Run(instance.name+"/"+tc.name, func(t *testing.T) {
				destination := types.GenRepo{URL: instance.url, Organization: "example"}
				switch tc.auth {
				case "app":
					destination.AppID = 99
					destination.AppInstallationID = 4242
					destination.AppPrivateKeyFile = keypath
					destination.Token = "unused-configured-token"
				case "pat":
					destination.Token = wantToken
				case "environment":
					destination.Token = "GITHUB_DESTINATION_TEST_TOKEN"
				case "file":
					destination.TokenFile = tokenFile
				}

				created, failed := false, false
				// These fixtures rely on clients using http.DefaultTransport to intercept github.com requests.
				oldTransport := http.DefaultTransport
				t.Cleanup(func() { http.DefaultTransport = oldTransport })
				http.DefaultTransport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
					w := httptest.NewRecorder()
					w.Header().Set("Content-Type", "application/json")
					if !strings.HasPrefix(r.URL.String(), instance.apiURL+"/") {
						t.Errorf("unexpected API URL: %s", r.URL)
						w.WriteHeader(http.StatusNotFound)
						return w.Result(), nil
					}
					endpoint := strings.TrimPrefix(r.URL.String(), instance.apiURL)
					if endpoint == "/app/installations/4242/access_tokens" {
						if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
							t.Error("installation token request must use POST and App JWT authentication")
						}
					} else if !strings.HasSuffix(r.Header.Get("Authorization"), " "+wantToken) {
						t.Error("API request did not use the resolved token")
					}
					if endpoint == tc.failAt {
						failed = true
						w.WriteHeader(http.StatusForbidden)
						return w.Result(), nil
					}
					switch r.Method + " " + endpoint {
					case "POST /app/installations/4242/access_tokens":
						w.WriteHeader(http.StatusCreated)
						_ = json.NewEncoder(w).Encode(map[string]string{
							"token": wantToken, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
						})
					case "GET /orgs/example":
						_, _ = w.WriteString(`{"login":"example"}`)
					case "GET /repos/example/repo":
						if tc.create {
							w.WriteHeader(http.StatusNotFound)
							_, _ = w.WriteString(`{"message":"Not Found"}`)
						} else {
							_ = json.NewEncoder(w).Encode(map[string]string{"clone_url": instance.cloneURL})
						}
					case "POST /orgs/example/repos":
						created = true
						w.WriteHeader(http.StatusCreated)
						_ = json.NewEncoder(w).Encode(map[string]string{"clone_url": instance.cloneURL})
					default:
						t.Errorf("unexpected request: %s %s", r.Method, r.URL)
						w.WriteHeader(http.StatusNotFound)
					}
					return w.Result(), nil
				})

				cloneURL, token, err := GetOrCreate(destination, types.Repo{Name: "repo"})
				if tc.failAt != "" {
					if !failed || err == nil || cloneURL != "" || token != "" {
						t.Fatalf("API error returned (%q, %q, %v), want empty URL and token with an error", cloneURL, token, err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if cloneURL != instance.cloneURL || token != wantToken {
					t.Fatalf("GetOrCreate() = (%q, %q), want (%q, %q)", cloneURL, token, instance.cloneURL, wantToken)
				}
				if created != tc.create {
					t.Fatalf("repository created = %v, want %v", created, tc.create)
				}
			})
		}
	}
}

func TestGetIssuesRetriesTransportError(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		client := github.NewClient(&http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
			attempts++
			if attempts == 1 {
				return nil, io.ErrUnexpectedEOF
			}
			w := httptest.NewRecorder()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.WriteString(`[{"number":42}]`)
			return w.Result(), nil
		})})
		repo := &github.Repository{Name: github.String("repo"), Owner: &github.User{Login: github.String("owner")}}

		issues := GetIssues(repo, client, types.GenRepo{Issues: true})
		if attempts != 2 {
			t.Errorf("got %d requests, want 2", attempts)
		}
		if _, ok := issues["42"]; len(issues) != 1 || !ok {
			t.Errorf("GetIssues() = %v, want issue 42 only", issues)
		}
	})
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

//nolint:paralleltest // Replaces http.DefaultTransport and mutates package-level sub logger.
func TestGetOrCreateUserDefaultsPrivateAndReturnsSSH(t *testing.T) {
	var createdPayload map[string]any
	oldTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = oldTransport })
	http.DefaultTransport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /user":
			_, _ = w.WriteString(`{"login":"alice"}`)
		case "GET /repos/alice/demo":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.WriteString(`{"message":"Not Found"}`)
		case "POST /user/repos":
			if err := json.NewDecoder(r.Body).Decode(&createdPayload); err != nil {
				t.Errorf("decode create body: %v", err)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.WriteString(`{"clone_url":"https://github.com/alice/demo.git","ssh_url":"git@github.com:alice/demo.git"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
		return w.Result(), nil
	})

	url, _, err := GetOrCreate(types.GenRepo{Token: "tok", SSH: true}, types.Repo{Name: "demo"})
	if err != nil {
		t.Fatalf("GetOrCreate() error = %v", err)
	}
	if url != "git@github.com:alice/demo.git" {
		t.Fatalf("GetOrCreate(SSH) = %q, want git@github.com:alice/demo.git", url)
	}
	if got := createdPayload["visibility"]; got != "private" {
		t.Fatalf("created visibility = %v, want private", got)
	}
	if got := createdPayload["private"]; got != true {
		t.Fatalf("created private = %v, want true", got)
	}
}

//nolint:paralleltest // Replaces the global logger.
func TestGetIssuesReportsErrorWhenGivingUp(t *testing.T) {
	var logs bytes.Buffer
	oldLogger := log.Logger
	log.Logger = zerolog.New(&logs)
	t.Cleanup(func() { log.Logger = oldLogger })

	synctest.Test(t, func(*testing.T) {
		client := github.NewClient(&http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
			return nil, io.ErrUnexpectedEOF
		})})
		repo := &github.Repository{Name: github.Ptr("repo"), Owner: &github.User{Login: github.Ptr("owner")}}

		GetIssues(repo, client, types.GenRepo{Issues: true})
	})

	if got := strings.Count(logs.String(), `"level":"error"`); got != 1 {
		t.Fatalf("got %d errors, want 1:\n%s", got, logs.String())
	}
}

func TestAddWikiSetsNoTokenUser(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// GitHub rejects a token that is sent with an empty username.
		if user, _, ok := r.BasicAuth(); !ok || user == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		ref := strings.Repeat("1", 40) + " refs/heads/master\x00\n"
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		_, _ = fmt.Fprintf(w, "001e# service=git-upload-pack\n0000%04x%s0000", len(ref)+4, ref)
	}))
	defer server.Close()

	r := github.Repository{
		Name:     github.Ptr("app"),
		HasWiki:  github.Ptr(true),
		CloneURL: github.Ptr(server.URL + "/octocat/app.git"),
	}

	wiki := addWiki(r, types.GenRepo{Wiki: true}, "token", "github.com", false)
	if wiki.Name != "app.wiki" {
		t.Fatalf("wiki name = %q, want app.wiki", wiki.Name)
	}
	if !wiki.NoTokenUser {
		t.Fatal("wiki must be cloned with the token user, like its repository")
	}
}
