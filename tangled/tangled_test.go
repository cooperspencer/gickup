package tangled

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cooperspencer/gickup/types"
)

func TestGetListsTangledRepositories(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/xrpc/com.atproto.repo.listRecords" {
			t.Errorf("path = %s", r.URL.Path)
		}
		query := r.URL.Query()
		if query.Get("repo") != "did:plc:test" || query.Get("collection") != repoCollection {
			t.Errorf("query = %s", r.URL.RawQuery)
		}

		cursor := query.Get("cursor")
		response := recordResponse{}
		switch cursor {
		case "":
			response.Cursor = "next"
			response.Records = []record{{
				URI: "at://did:plc:test/sh.tangled.repo/core",
				Value: recordValue{
					Name:        "core",
					Knot:        "knot1.tangled.sh",
					Description: "first",
					CreatedAt:   time.Now().UTC().Format(time.RFC3339),
				},
			}}
		case "next":
			response.Records = []record{
				{
					URI: "at://did:plc:test/sh.tangled.repo/old",
					Value: recordValue{
						Name:      "old",
						CreatedAt: time.Now().UTC().Add(-48 * time.Hour).Format(time.RFC3339),
					},
				},
				{
					URI:   "at://did:plc:test/sh.tangled.repo/skipped",
					Value: recordValue{Name: "skipped"},
				},
			}
		default:
			t.Errorf("cursor = %q", cursor)
		}

		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Errorf("encode response: %v", err)
		}
	}))
	defer server.Close()

	conf := &types.Conf{Source: types.Source{Tangled: []types.GenRepo{{
		URL:     server.URL,
		User:    "did:plc:test",
		Exclude: []string{"skipped"},
		Filter:  types.Filter{LastActivityString: "24h"},
	}}}}

	repos, ran := Get(conf)
	if !ran {
		t.Fatal("expected tangled adapter to run")
	}
	if len(repos) != 1 {
		t.Fatalf("got %d repos, want 1", len(repos))
	}
	if repos[0].Name != "core" || repos[0].Owner != "did:plc:test" {
		t.Fatalf("unexpected repo: %#v", repos[0])
	}
	if repos[0].URL != "https://tangled.org/did:plc:test/core" {
		t.Fatalf("url = %s", repos[0].URL)
	}
	if repos[0].SSHURL != "git@knot1.tangled.sh:did:plc:test/core" {
		t.Fatalf("ssh url = %s", repos[0].SSHURL)
	}
}

func TestRepoNameUsesRecordKey(t *testing.T) {
	t.Parallel()

	got := repoName(record{URI: "at://did:plc:test/sh.tangled.repo/core"})
	if got != "core" {
		t.Fatalf("repoName() = %q", got)
	}
}
