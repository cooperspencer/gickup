package gitlab

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cooperspencer/gickup/types"
	gitlab "gitlab.com/gitlab-org/api/client-go"
)

func TestGetRepoVisibility(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		configured    string
		sourcePrivate bool
		want          gitlab.VisibilityValue
	}{
		{name: "private overrides public source", configured: "private", want: gitlab.PrivateVisibility},
		{name: "public overrides private source", configured: "public", sourcePrivate: true, want: gitlab.PublicVisibility},
		{name: "empty follows private source", sourcePrivate: true, want: gitlab.PrivateVisibility},
		{name: "empty follows public source", want: gitlab.PublicVisibility},
		{name: "source follows private source", configured: "source", sourcePrivate: true, want: gitlab.PrivateVisibility},
		{name: "source follows public source", configured: "source", want: gitlab.PublicVisibility},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := getRepoVisibility(test.configured, test.sourcePrivate); got != test.want {
				t.Fatalf("getRepoVisibility(%q, %t) = %q, want %q", test.configured, test.sourcePrivate, got, test.want)
			}
		})
	}
}

//nolint:paralleltest // Mutates package-level issueRetryDelay and sub logger.
func TestGetIssuesNetworkErrorDoesNotPanic(t *testing.T) {
	origDelay := issueRetryDelay
	issueRetryDelay = time.Millisecond
	t.Cleanup(func() { issueRetryDelay = origDelay })

	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := server.URL
	server.Close()

	client, err := gitlab.NewClient("tok", gitlab.WithBaseURL(closedURL), gitlab.WithCustomRetryMax(0))
	if err != nil {
		t.Fatalf("gitlab.NewClient() error = %v", err)
	}

	issues := GetIssues(&gitlab.Project{ID: 1, Name: "demo"}, client, types.GenRepo{Issues: true})
	if len(issues) != 0 {
		t.Fatalf("expected 0 issues on network error, got %d", len(issues))
	}
}
