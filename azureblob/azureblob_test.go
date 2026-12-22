package azureblob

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

func TestDeleteObjectsNotInRepoAfterBranchPathConflict(t *testing.T) {
	t.Parallel()

	// "old" was deleted upstream and "feature/x" was replaced by "feature".
	directory := t.TempDir()
	heads := filepath.Join(directory, "repo", "refs", "heads")
	if err := os.MkdirAll(heads, 0o755); err != nil {
		t.Fatalf("mkdir refs: %v", err)
	}
	if err := os.WriteFile(filepath.Join(heads, "feature"), []byte("sha"), 0o644); err != nil {
		t.Fatalf("write feature: %v", err)
	}

	var deleted []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted = append(deleted, strings.TrimPrefix(r.URL.Path, "/container/"))
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<EnumerationResults><Blobs>`+
			`<Blob><Name>repo/refs/heads/feature</Name></Blob>`+
			`<Blob><Name>repo/refs/heads/feature/x</Name></Blob>`+
			`<Blob><Name>repo/refs/heads/old</Name></Blob>`+
			`</Blobs></EnumerationResults>`)
	}))
	defer server.Close()

	blobstorage := types.AzureBlob{Url: server.URL, Container: "container"}
	client, err := NewAzureBlobClient(blobstorage)
	if err != nil {
		t.Fatalf("NewAzureBlobClient() error = %v", err)
	}
	if err := DeleteObjectsNotInRepo(directory, "repo", blobstorage, client); err != nil {
		t.Fatalf("DeleteObjectsNotInRepo() error = %v", err)
	}

	want := []string{"repo/refs/heads/feature/x", "repo/refs/heads/old"}
	if !slices.Equal(deleted, want) {
		t.Fatalf("deleted = %q, want %q", deleted, want)
	}
}
