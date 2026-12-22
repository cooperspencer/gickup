package s3

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cooperspencer/gickup/types"
)

func TestGetCredentialsStaticCredsReturnsStaticValues(t *testing.T) {
	t.Parallel()

	s3repo := types.S3Repo{
		UseStaticCreds: true,
		AccessKey:      "test-access",
		SecretKey:      "test-secret",
		Token:          "test-token",
	}

	creds := getCredentials(s3repo)
	if creds == nil {
		t.Fatal("expected non-nil credentials")
	}

	val, err := creds.Get()
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}

	if val.AccessKeyID != "test-access" {
		t.Fatalf("AccessKeyID = %q, want %q", val.AccessKeyID, "test-access")
	}

	if val.SecretAccessKey != "test-secret" {
		t.Fatalf("SecretAccessKey = %q, want %q", val.SecretAccessKey, "test-secret")
	}

	if val.SessionToken != "test-token" {
		t.Fatalf("SessionToken = %q, want %q", val.SessionToken, "test-token")
	}
}

func TestGetCredentialsIAMReturnsNonNil(t *testing.T) {
	t.Parallel()

	creds := getCredentials(types.S3Repo{UseStaticCreds: false})
	if creds == nil {
		t.Fatal("expected non-nil IAM credentials")
	}
}

func TestDeleteObjectsNotInRepoAfterBranchPathConflict(t *testing.T) {
	t.Parallel()

	// "old" was deleted upstream, "feature/x" was replaced by "feature" and
	// "fix" by "fix/y".
	directory := t.TempDir()
	heads := filepath.Join(directory, "repo", "refs", "heads")
	if err := os.MkdirAll(filepath.Join(heads, "fix"), 0o755); err != nil {
		t.Fatalf("mkdir refs: %v", err)
	}
	for _, name := range []string{"feature", filepath.Join("fix", "y")} {
		if err := os.WriteFile(filepath.Join(heads, name), []byte("sha"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	var deleted []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted = append(deleted, strings.TrimPrefix(r.URL.Path, "/bucket/"))
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// The key ending in "/" is a folder marker.
		fmt.Fprint(w, `<ListBucketResult>`+
			`<Contents><Key>repo/refs/heads/</Key></Contents>`+
			`<Contents><Key>repo/refs/heads/feature</Key></Contents>`+
			`<Contents><Key>repo/refs/heads/feature/x</Key></Contents>`+
			`<Contents><Key>repo/refs/heads/fix</Key></Contents>`+
			`<Contents><Key>repo/refs/heads/fix/y</Key></Contents>`+
			`<Contents><Key>repo/refs/heads/old</Key></Contents>`+
			`</ListBucketResult>`)
	}))
	defer server.Close()

	err := DeleteObjectsNotInRepo(directory, "repo", types.S3Repo{
		Endpoint:       strings.TrimPrefix(server.URL, "http://"),
		Bucket:         "bucket",
		Region:         "us-east-1",
		UseStaticCreds: true,
		AccessKey:      "test-access",
		SecretKey:      "test-secret",
	})
	if err != nil {
		t.Fatalf("DeleteObjectsNotInRepo() error = %v", err)
	}

	want := []string{"repo/refs/heads/feature/x", "repo/refs/heads/fix", "repo/refs/heads/old"}
	if !slices.Equal(deleted, want) {
		t.Fatalf("deleted = %q, want %q", deleted, want)
	}
}
