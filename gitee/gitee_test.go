package gitee

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cooperspencer/gickup/types"
)

func TestProjectMatches(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"暂停", "关闭", "已归档", "Archived", "closed"} { //nolint:gosmopolitan // Gitee archive status values are Chinese.
		p := project{Status: status}
		if p.matches(types.Filter{ExcludeArchived: true}) || !p.matches(types.Filter{}) {
			t.Errorf("unexpected archive filtering for %q", status)
		}
	}
	for _, status := range []string{"开始", "开启", ""} { //nolint:gosmopolitan // Gitee archive status values are Chinese.
		if !(project{Status: status}).matches(types.Filter{ExcludeArchived: true}) {
			t.Errorf("unexpected exclusion of %q", status)
		}
	}
	var p project
	if err := json.Unmarshal([]byte(`{"updated_at":"2099-01-01T00:00:00Z","pushed_at":"2020-01-01T00:00:00Z"}`), &p); err != nil {
		t.Fatal(err)
	}
	f := types.Filter{LastActivityDuration: time.Hour}
	if p.matches(f) || (project{}).matches(f) || !(project{Pushed: time.Now()}).matches(f) {
		t.Error("activity must be based on the last push")
	}
}

//nolint:paralleltest // Get mutates package-level logger.
func TestIncompleteSource(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v5/user" {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"permission denied: test+secret test%2Bsecret"}`)
			return
		}
		if r.URL.Query().Get("page") == "2" {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"permission denied"}`)
			return
		}
		switch r.URL.Path {
		case "/api/v5/users/alice/repos":
			w.Header().Set("Total_page", "2")
			fmt.Fprint(w, `[{"full_name":"alice/incomplete"}]`)
		case "/api/v5/users/bob/repos":
			fmt.Fprint(w, `[{"full_name":"bob/first"},{"full_name":"bob/second","has_issues":true}]`)
		case "/api/v5/repos/bob/second/issues":
			w.Header().Set("Total_page", "2")
			fmt.Fprint(w, `[{"number":"I123"}]`)
		case "/api/v5/users/carol/repos":
			fmt.Fprint(w, `[{"full_name":"carol/complete"}]`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()
	repos, _ := Get(&types.Conf{Source: types.Source{Gitee: []types.GenRepo{
		{URL: server.URL, User: "alice"}, {URL: server.URL, User: "bob", Issues: true}, {URL: server.URL, User: "carol"},
	}}})
	if len(repos) != 4 || repos[0].Name != "incomplete" || repos[1].Name != "first" || repos[2].Name != "second" || repos[3].Name != "complete" {
		t.Errorf("expected partial results from failed sources, got %+v", repos)
	}
	_, err := newClient(server.URL, "test+secret").login()
	if err == nil || !strings.Contains(err.Error(), "permission denied") || strings.Contains(err.Error(), "secret") {
		t.Errorf("expected redacted API error: %v", err)
	}
}

//nolint:paralleltest // Get mutates package-level logger.
func TestGetPublicRepositories(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Has("access_token") || q.Get("per_page") != "100" {
			t.Errorf("unexpected query %v", q)
		}
		switch r.URL.Path {
		case "/api/v5/users/alice/repos":
			if q.Get("type") != "personal" {
				t.Error("expected personal repositories")
			}
			if q.Get("page") == "1" {
				fmt.Fprintf(w, `[%s{"full_name":"alice/other","language":"Java"}]`, strings.Repeat(`{"full_name":"alice/fork","fork":true,"language":"Go"},`, 99))
				return
			}
			fmt.Fprint(w, `[{"full_name":"alice/demo","language":"GO"},{"full_name":"alice/skip","language":"Go"}]`)
		case "/api/v5/orgs/team/repos":
			fmt.Fprint(w, `[{"full_name":"team/lib","name":"Display","owner":{"login":"alice"},"language":"Go","has_issues":true},
				{"full_name":"team/lib","language":"Go"},{"full_name":"team/other","language":"Java"}]`)
		case "/api/v5/repos/team/lib/issues":
			if q.Get("state") != "all" {
				t.Error("missing closed issues")
			}
			fmt.Fprint(w, `[{"number":"I123","title":"sample"}]`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	conf := &types.Conf{Source: types.Source{Gitee: []types.GenRepo{{
		URL: server.URL + "/api/v5/", User: "alice", Issues: true,
		IncludeOrgs: []string{"team", "ignored"}, ExcludeOrgs: []string{"ignored"},
		Exclude: []string{"skip"}, Filter: types.Filter{Languages: []string{"go"}, ExcludeForks: true},
	}}}}
	repos, ran := Get(conf)
	if !ran || len(repos) != 2 || repos[0].Name != "demo" {
		t.Fatalf("unexpected repos: %+v", repos)
	}
	if repos[1].Owner != "team" || repos[1].URL != server.URL+"/team/lib.git" || repos[1].Issues["I123"] == nil {
		t.Fatalf("unexpected organization repository: %+v", repos[1])
	}
}

//nolint:paralleltest // Get mutates package-level logger.
func TestGetAuthenticated(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("access_token") || r.Header.Get("Authorization") != "Bearer tok" {
			t.Error("expected bearer authentication only")
		}
		switch r.URL.Path {
		case "/api/v5/user":
			fmt.Fprint(w, `{"login":"alice"}`)
		case "/api/v5/user/repos":
			if r.URL.Query().Get("affiliation") != "owner,collaborator,organization_member" {
				t.Errorf("unexpected affiliation %q", r.URL.Query().Get("affiliation"))
			}
			fmt.Fprint(w, `[{"full_name":"team/lib","internal":true},{"full_name":"huluntt/test"},{"full_name":"team/other"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	repos, ran := Get(&types.Conf{Source: types.Source{Gitee: []types.GenRepo{{
		URL: server.URL, Token: "tok", Include: []string{"lib", "test"},
	}}}})
	if !ran || len(repos) != 2 || !repos[0].Private || repos[0].Origin.User != "alice" || repos[0].Token != "tok" {
		t.Fatalf("unexpected repos: %+v", repos)
	}
	if repos[1].Owner != "huluntt" || repos[1].Name != "test" {
		t.Fatalf("expected collaborator repository, got %+v", repos[1])
	}
}

func TestGetOrCreate(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v5/user":
			fmt.Fprint(w, `{"login":"alice"}`)
		case "GET /api/v5/repos/alice/new":
			http.NotFound(w, r)
		case "POST /api/v5/user/repos":
			if r.PostFormValue("private") != "true" || r.PostFormValue("access_token") != "tok" {
				t.Error("invalid creation form")
			}
			w.WriteHeader(http.StatusCreated)
			switch r.PostFormValue("path") {
			case "new":
				fmt.Fprint(w, `{"full_name":"alice/new","private":true}`)
			case "public":
				fmt.Fprint(w, `{"full_name":"alice/public","private":true}`)
			default:
				t.Errorf("unexpected personal create path %s", r.PostFormValue("path"))
			}
		case "GET /api/v5/repos/alice/public":
			http.NotFound(w, r)
		case "GET /api/v5/repos/team/lib":
			fmt.Fprint(w, `{"full_name":"team/lib"}`)
		case "GET /api/v5/repos/team/public":
			http.NotFound(w, r)
		case "POST /api/v5/orgs/team/repos":
			if r.PostFormValue("private") != "false" {
				t.Error("expected public organization repository")
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"full_name":"team/public","private":false}`)
		case "GET /api/v5/repos/team/blocked":
			w.WriteHeader(http.StatusForbidden)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	d := types.GenRepo{URL: server.URL, Token: "tok"}
	address, login, err := GetOrCreate(d, types.Repo{Name: "new"})
	if err != nil || login != "alice" || address != server.URL+"/alice/new.git" {
		t.Fatalf("unexpected destination: %s %s %v", address, login, err)
	}
	d.Visibility.Repositories = "public"
	address, _, err = GetOrCreate(d, types.Repo{Name: "public"})
	if err != nil || address != server.URL+"/alice/public.git" {
		t.Fatalf("unexpected public personal destination: %s %v", address, err)
	}
	d.Visibility.Repositories = ""
	d.Organization, d.SSH = "team", true
	address, _, err = GetOrCreate(d, types.Repo{Name: "lib"})
	if err != nil || !strings.HasSuffix(address, ":team/lib.git") {
		t.Fatalf("unexpected SSH destination: %s %v", address, err)
	}
	d.SSH = false
	d.Visibility.Repositories = "public"
	address, _, err = GetOrCreate(d, types.Repo{Name: "public"})
	if err != nil || address != server.URL+"/team/public.git" {
		t.Fatalf("unexpected public organization destination: %s %v", address, err)
	}
	d.SSH = true
	address, _, err = GetOrCreate(d, types.Repo{Name: "lib", Private: true})
	if err != nil || !strings.HasSuffix(address, ":team/lib.git") {
		t.Fatalf("expected existing destination to be reused: %s %v", address, err)
	}
	if _, _, err := GetOrCreate(d, types.Repo{Name: "blocked", Private: true}); err == nil {
		t.Error("expected to reject blocked")
	}
}

func TestPublishPersonalRepository(t *testing.T) {
	t.Parallel()
	patched := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v5/user":
			fmt.Fprint(w, `{"login":"alice"}`)
		case "GET /api/v5/repos/alice/public":
			fmt.Fprint(w, `{"full_name":"alice/public","private":true}`)
		case "GET /api/v5/repos/alice/retry":
			fmt.Fprint(w, `{"full_name":"alice/retry","private":true}`)
		case "GET /api/v5/repos/alice/already":
			fmt.Fprint(w, `{"full_name":"alice/already","private":false}`)
		case "PATCH /api/v5/repos/alice/public", "PATCH /api/v5/repos/alice/retry":
			if r.PostFormValue("name") == "" || r.PostFormValue("private") != "false" || r.PostFormValue("access_token") != "tok" {
				t.Error("invalid visibility update form")
			}
			patched[r.URL.Path]++
			if r.URL.Path == "/api/v5/repos/alice/public" {
				fmt.Fprint(w, `{"full_name":"alice/public","private":false}`)
				return
			}
			fmt.Fprint(w, `{"full_name":"alice/retry","private":false}`)
		case "PATCH /api/v5/repos/alice/patchfail":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"visibility update failed"}`)
		case "GET /api/v5/repos/alice/patchfail":
			fmt.Fprint(w, `{"full_name":"alice/patchfail","private":true}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	d := types.GenRepo{URL: server.URL, Token: "tok", Visibility: types.Visibility{Repositories: "public"}}
	if err := Publish(d, types.Repo{Name: "public"}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if err := Publish(d, types.Repo{Name: "already"}); err != nil {
		t.Fatalf("already public: %v", err)
	}
	if err := Publish(d, types.Repo{Name: "retry"}); err != nil {
		t.Fatalf("retry publish: %v", err)
	}
	if err := Publish(d, types.Repo{Name: "patchfail"}); err == nil {
		t.Fatal("expected PATCH failure")
	}
	if patched["/api/v5/repos/alice/public"] != 1 || patched["/api/v5/repos/alice/retry"] != 1 {
		t.Fatalf("unexpected patches: %v", patched)
	}
}
