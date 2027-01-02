package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cooperspencer/gickup/types"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func TestTildeReplacement_NoAction(t *testing.T) {
	t.Parallel()

	if path := "/boop"; substituteHomeForTildeInPath(path) != path {
		t.Error("Altered path when no alteration was expected")
	}
}

func TestTildeReplacement_TildeOnly(t *testing.T) {
	t.Parallel()

	if path := "~"; substituteHomeForTildeInPath(path) == path {
		t.Error("Path unaltered when alteration was expected")
	}
}

func TestTildeReplacement_TildeDir(t *testing.T) {
	t.Parallel()

	path := "~/boop"
	actual := substituteHomeForTildeInPath(path)
	if strings.HasPrefix(actual, "~") {
		t.Error("Altered path still contains ~")
	}

	if !strings.HasSuffix(actual, "boop") {
		t.Error("Altered path does not end with directory to be retained")
	}
}

func TestReadConfigFile_InheritsPushConfigsAndExpandsHome(t *testing.T) {
	t.Parallel()

	config := `destination:
  local:
    - path: "~/primary"
metrics:
  push:
    ntfy:
      - url: "https://ntfy.sh/topic"
        token: "secret"
---
destination:
  local:
    - path: "/tmp/secondary"
`
	f, err := os.CreateTemp(t.TempDir(), "gickup-test-*.yml")
	if err != nil {
		t.Fatalf("create temp file: %v", err)
	}
	configPath := f.Name()
	if _, err := f.WriteString(config); err != nil {
		t.Fatalf("write config: %v", err)
	}
	f.Close()

	confs := readConfigFile(configPath)
	if len(confs) != 2 {
		t.Fatalf("expected 2 configs, got %d", len(confs))
	}

	if got := confs[0].Destination.Local[0].Path; strings.HasPrefix(got, "~") {
		t.Fatalf("expected home expansion, got %q", got)
	}

	if diff := len(confs[1].Metrics.PushConfigs.Ntfy); diff != 1 {
		t.Fatalf("expected inherited ntfy config, got %d entries", diff)
	}

	if got := confs[1].Metrics.PushConfigs.Ntfy[0]; got.Url != "https://ntfy.sh/topic" || got.Token != "secret" {
		t.Fatalf("unexpected inherited push config: %+v", got)
	}

	if len(confs[0].Metrics.PushConfigs.Ntfy) != 1 {
		t.Fatal("expected initial push config to be populated")
	}
}

func TestReadConfigFile_ExpandsHomeInFileBackedConfigKeys(t *testing.T) {
	t.Parallel()

	config := `source:
  github:
    - token_file: "~/github-token"
      sshkey: "~/github-ssh"
      app_private_key_file: "~/github-app.pem"
destination:
  gitea:
    - token_file: "~/gitea-token"
      sshkey: "~/gitea-ssh"
      app_private_key_file: "~/gitea-app.pem"
log:
  file-logging:
    dir: "~/gickup-logs"
    file: "gickup.log"
`
	f, err := os.CreateTemp(t.TempDir(), "gickup-test-*.yml")
	if err != nil {
		t.Fatalf("create temp file: %v", err)
	}
	configPath := f.Name()
	if _, err := f.WriteString(config); err != nil {
		t.Fatalf("write config: %v", err)
	}
	f.Close()

	confs := readConfigFile(configPath)
	if len(confs) != 1 {
		t.Fatalf("expected 1 config, got %d", len(confs))
	}

	source := confs[0].Source.Github[0]
	for name, path := range map[string]string{
		"source token_file":           source.TokenFile,
		"source sshkey":               source.SSHKey,
		"source app_private_key_file": source.AppPrivateKeyFile,
	} {
		if strings.HasPrefix(path, "~") {
			t.Fatalf("%s was not expanded: %q", name, path)
		}
	}

	destination := confs[0].Destination.Gitea[0]
	for name, path := range map[string]string{
		"destination token_file":           destination.TokenFile,
		"destination sshkey":               destination.SSHKey,
		"destination app_private_key_file": destination.AppPrivateKeyFile,
		"log file-logging dir":             confs[0].Log.FileLogging.Dir,
	} {
		if strings.HasPrefix(path, "~") {
			t.Fatalf("%s was not expanded: %q", name, path)
		}
	}
}

func TestReadConfigFile_FRGConfigAndHomeExpansion(t *testing.T) {
	t.Parallel()

	config := `source:
  frg:
    - url: "https://frg.example.com"
      token_file: "~/frg-src-token"
      sshkey: "~/frg-src-key"
destination:
  frg:
    - url: "https://frg-backup.example.com"
      token_file: "~/frg-dst-token"
      sshkey: "~/frg-dst-key"
      createorg: true
      lfs: true
      mirror:
        enabled: true
        mirrorinterval: "4h"
`
	f, err := os.CreateTemp(t.TempDir(), "gickup-frg-*.yml")
	if err != nil {
		t.Fatalf("create temp file: %v", err)
	}
	configPath := f.Name()
	if _, err := f.WriteString(config); err != nil {
		t.Fatalf("write config: %v", err)
	}
	f.Close()

	confs := readConfigFile(configPath)
	if len(confs) != 1 {
		t.Fatalf("expected 1 config, got %d", len(confs))
	}

	if len(confs[0].Source.FRG) != 1 || len(confs[0].Destination.FRG) != 1 {
		t.Fatalf("expected 1 frg source and 1 frg destination, got %d and %d", len(confs[0].Source.FRG), len(confs[0].Destination.FRG))
	}

	src := confs[0].Source.FRG[0]
	dst := confs[0].Destination.FRG[0]
	for name, p := range map[string]string{
		"frg source token_file":      src.TokenFile,
		"frg source sshkey":          src.SSHKey,
		"frg destination token_file": dst.TokenFile,
		"frg destination sshkey":     dst.SSHKey,
	} {
		if strings.HasPrefix(p, "~") {
			t.Fatalf("%s was not expanded: %q", name, p)
		}
	}
	if !dst.CreateOrg || !dst.LFS || !dst.Mirror.Enabled || dst.Mirror.MirrorInterval != "4h" {
		t.Fatalf("unexpected frg destination config: %+v", dst)
	}
}

func TestReadConfigFile_S3UseStaticCredsTrue(t *testing.T) {
	t.Parallel()

	config := `destination:
  s3:
    - bucket: "my-bucket"
      endpoint: "s3.example.com"
      use_static_creds: true
      accesskey: "AKID"
      secretkey: "SECRET"
`
	f, err := os.CreateTemp(t.TempDir(), "gickup-test-*.yml")
	if err != nil {
		t.Fatalf("create temp file: %v", err)
	}
	configPath := f.Name()
	if _, err := f.WriteString(config); err != nil {
		t.Fatalf("write config: %v", err)
	}
	f.Close()

	confs := readConfigFile(configPath)
	if len(confs) != 1 {
		t.Fatalf("expected 1 config, got %d", len(confs))
	}

	s3 := confs[0].Destination.S3
	if len(s3) != 1 {
		t.Fatalf("expected 1 S3 destination, got %d", len(s3))
	}

	if !s3[0].UseStaticCreds {
		t.Fatal("expected UseStaticCreds to be true")
	}
}

func TestReadConfigFile_S3UseStaticCredsFalse(t *testing.T) {
	t.Parallel()

	config := `destination:
  s3:
    - bucket: "my-bucket"
      endpoint: "s3.example.com"
      use_static_creds: false
`
	f, err := os.CreateTemp(t.TempDir(), "gickup-test-*.yml")
	if err != nil {
		t.Fatalf("create temp file: %v", err)
	}
	configPath := f.Name()
	if _, err := f.WriteString(config); err != nil {
		t.Fatalf("write config: %v", err)
	}
	f.Close()

	confs := readConfigFile(configPath)
	if len(confs) != 1 {
		t.Fatalf("expected 1 config, got %d", len(confs))
	}

	s3 := confs[0].Destination.S3
	if len(s3) != 1 {
		t.Fatalf("expected 1 S3 destination, got %d", len(s3))
	}

	if s3[0].UseStaticCreds {
		t.Fatal("expected UseStaticCreds to be false")
	}
}

func TestReadConfigFile_S3UseStaticCredsResolvesEnvVars(t *testing.T) {
	t.Setenv("TEST_S3_ACCESS", "resolved-access")
	t.Setenv("TEST_S3_SECRET", "resolved-secret")

	config := `destination:
  s3:
    - bucket: "my-bucket"
      endpoint: "s3.example.com"
      use_static_creds: true
      accesskey: "TEST_S3_ACCESS"
      secretkey: "TEST_S3_SECRET"
`
	f, err := os.CreateTemp(t.TempDir(), "gickup-test-*.yml")
	if err != nil {
		t.Fatalf("create temp file: %v", err)
	}
	configPath := f.Name()
	if _, err := f.WriteString(config); err != nil {
		t.Fatalf("write config: %v", err)
	}
	f.Close()

	confs := readConfigFile(configPath)
	s3 := confs[0].Destination.S3[0]

	// Simulate the key resolution that backup() does when UseStaticCreds is true
	if !s3.UseStaticCreds {
		t.Fatal("expected UseStaticCreds to be true")
	}

	accessKey, err := s3.GetKey(s3.AccessKey)
	if err != nil {
		t.Fatalf("GetKey(accesskey) error = %v", err)
	}

	secretKey, err := s3.GetKey(s3.SecretKey)
	if err != nil {
		t.Fatalf("GetKey(secretkey) error = %v", err)
	}

	if accessKey != "resolved-access" {
		t.Fatalf("accesskey = %q, want resolved-access", accessKey)
	}

	if secretKey != "resolved-secret" {
		t.Fatalf("secretkey = %q, want resolved-secret", secretKey)
	}
}

func TestReadConfigFile_S3UseStaticCredsAbsentSkipsKeyResolution(t *testing.T) {
	t.Parallel()

	config := `destination:
  s3:
    - bucket: "my-bucket"
      endpoint: "s3.example.com"
`
	f, err := os.CreateTemp(t.TempDir(), "gickup-test-*.yml")
	if err != nil {
		t.Fatalf("create temp file: %v", err)
	}
	configPath := f.Name()
	if _, err := f.WriteString(config); err != nil {
		t.Fatalf("write config: %v", err)
	}
	f.Close()

	confs := readConfigFile(configPath)
	s3 := confs[0].Destination.S3[0]

	// When UseStaticCreds is false (zero value), backup() skips key resolution entirely
	if s3.UseStaticCreds {
		t.Fatal("expected UseStaticCreds to be false when absent from config")
	}
}

func TestReadConfigFileWithErrHandlesEmptyAndInvalidFiles(t *testing.T) {
	t.Parallel()

	emptyPath := t.TempDir() + "/empty.yml"
	if err := os.WriteFile(emptyPath, []byte("\n---\n"), 0o600); err != nil {
		t.Fatalf("write empty config: %v", err)
	}
	confs, err := readConfigFileWithErr(emptyPath)
	if err != nil {
		t.Fatalf("readConfigFileWithErr(empty) error = %v", err)
	}
	if len(confs) != 0 {
		t.Fatalf("expected 0 configs for empty file, got %d", len(confs))
	}

	badPath := t.TempDir() + "/bad.yml"
	if err := os.WriteFile(badPath, []byte(":\n  - [invalid"), 0o600); err != nil {
		t.Fatalf("write invalid config: %v", err)
	}
	if _, err := readConfigFileWithErr(badPath); err == nil {
		t.Fatal("expected error for malformed YAML")
	}

	if _, err := readConfigFileWithErr(t.TempDir() + "/does-not-exist.yml"); err == nil {
		t.Fatal("expected error for missing config file")
	}
}

func TestReadConfigFromStdin(t *testing.T) {
	config := "cron: \"0 0 * * *\"\n"
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	if _, err := w.WriteString(config); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	w.Close()

	orig := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = orig })

	confs, err := readConfigFileWithErr("-")
	if err != nil {
		t.Fatalf("read config from stdin: %v", err)
	}
	if len(confs) != 1 {
		t.Fatalf("got %d configs, want 1", len(confs))
	}
	if confs[0].Cron != "0 0 * * *" {
		t.Fatalf("cron = %q, want the value piped in", confs[0].Cron)
	}
}

func TestRunBackupDoesNotMutatePushConfigEnvVarNames(t *testing.T) {
	const envKey = "TEST_GICKUP_NTFY_ENV"
	t.Setenv(envKey, "resolved-secret-value")

	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	conf := &types.Conf{
		Metrics: types.Metrics{
			PushConfigs: types.PushConfigs{
				Ntfy: []*types.PushConfig{{
					Url:   srv.URL,
					Token: envKey,
				}},
			},
		},
	}

	runBackup(conf, 0)

	if gotAuth != "Bearer resolved-secret-value" {
		t.Fatalf("ntfy Authorization = %q, want Bearer resolved-secret-value", gotAuth)
	}
	if conf.Metrics.PushConfigs.Ntfy[0].Token != envKey {
		t.Fatalf("PushConfig.Token was mutated to %q, want original env var name", conf.Metrics.PushConfigs.Ntfy[0].Token)
	}
}

//nolint:paralleltest // Calls backup which writes to global metrics.
func TestBackupDoesNotMutateRepoNameAcrossMultipleWebDAVDestinations(t *testing.T) {
	sourceDir := t.TempDir()
	repo, err := git.PlainInit(sourceDir, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceDir, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("README.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("init", &git.CommitOptions{
		Author: &object.Signature{Name: "t", Email: "t@example.com", When: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}

	var uploadedPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut || r.Method == "MKCOL" {
			if r.Method == http.MethodPut {
				uploadedPaths = append(uploadedPaths, r.URL.Path)
			}
			w.WriteHeader(http.StatusCreated)
			return
		}
		if r.Method == "PROPFIND" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	backup([]types.Repo{{
		Name:   "demo",
		URL:    sourceDir,
		Owner:  "alice",
		Hoster: "example.com",
	}}, &types.Conf{
		Destination: types.Destination{
			WebDAV: []types.WebDAVRepo{
				{Url: srv.URL, Path: "dest1", Structured: true, DateCreateDir: true},
				{Url: srv.URL, Path: "dest2", Structured: true, DateCreateDir: true},
			},
		},
	})

	foundDest1, foundDest2 := false, false
	for _, p := range uploadedPaths {
		if strings.Contains(p, "example.com/alice/example.com/alice") {
			t.Fatalf("repo name was double-prefixed across destinations: %s", p)
		}
		if strings.HasPrefix(p, "/dest1/") && strings.Contains(p, "/example.com/alice/demo/") {
			foundDest1 = true
		}
		if strings.HasPrefix(p, "/dest2/") && strings.Contains(p, "/example.com/alice/demo/") {
			foundDest2 = true
		}
	}
	if !foundDest1 || !foundDest2 {
		t.Fatalf("expected uploads to both dest1 and dest2 with clean structured paths, got %v", uploadedPaths)
	}
}

func TestInheritMetricsCopiesHeartbeatAndPushConfigs(t *testing.T) {
	t.Parallel()

	primary := &types.Conf{
		Metrics: types.Metrics{
			Heartbeat: types.HeartbeatConfig{
				URLs:        []string{"https://hc.example/ok"},
				FailureURLs: []string{"https://hc.example/fail"},
			},
			PushConfigs: types.PushConfigs{
				Ntfy: []*types.PushConfig{{Url: "https://ntfy.example/topic", Token: "tok"}},
			},
		},
	}
	secondary := &types.Conf{}
	inheritMetrics(secondary, primary)

	if len(secondary.Metrics.Heartbeat.URLs) != 1 || len(secondary.Metrics.Heartbeat.FailureURLs) != 1 {
		t.Fatalf("expected heartbeat inheritance, got %+v", secondary.Metrics.Heartbeat)
	}
	if len(secondary.Metrics.PushConfigs.Ntfy) != 1 {
		t.Fatalf("expected push config inheritance, got %+v", secondary.Metrics.PushConfigs)
	}
}

func TestIsWikiRepo(t *testing.T) {
	t.Parallel()

	if !isWikiRepo("demo.wiki") || !isWikiRepo("demo-docs") {
		t.Fatal("expected .wiki and -docs to be recognized as wiki repos")
	}
	if isWikiRepo("demo") {
		t.Fatal("did not expect plain repo name to be treated as wiki")
	}
}

func TestInheritConfigValuesPropagatesGitCMD(t *testing.T) {
	t.Parallel()

	confs := []*types.Conf{
		{GitCMD: true, Cron: "0 0 * * *"},
		{},
	}
	inheritConfigValues(confs)

	if !confs[1].GitCMD {
		t.Fatal("expected GitCMD to inherit from primary config document")
	}
	if confs[1].Cron != "0 0 * * *" {
		t.Fatalf("Cron = %q, want inherited cron", confs[1].Cron)
	}
}

func TestReadConfigParsesGitCMD(t *testing.T) {
	t.Parallel()

	cfgPath := filepath.Join(t.TempDir(), "conf.yml")
	content := `gitcmd: true
destination:
  local:
    - path: /tmp/backups
      gitcmd: true
`
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	confs := readConfigFile(cfgPath)
	if len(confs) != 1 {
		t.Fatalf("len(confs) = %d, want 1", len(confs))
	}
	if !confs[0].GitCMD {
		t.Fatal("expected top-level gitcmd: true")
	}
	if len(confs[0].Destination.Local) != 1 || !confs[0].Destination.Local[0].GitCMD {
		t.Fatalf("expected destination.local[0].gitcmd: true, got %+v", confs[0].Destination.Local)
	}
}

func TestReadConfigFileWithErrSetupStates(t *testing.T) {
	t.Parallel()

	file := t.TempDir() + "/conf.yml"
	if _, err := readConfigFileWithErr(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing config: %v", err)
	}
	for _, content := range []string{"", "# empty config\n", "{}"} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		confs, err := readConfigFileWithErr(file)
		if err != nil || len(confs) != 0 {
			t.Fatalf("empty config: %v, %v", confs, err)
		}
	}
	if err := os.WriteFile(file, []byte("source: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfigFileWithErr(file); err == nil {
		t.Fatal("invalid configuration accepted")
	}
}

func TestBuildWebUIConfigInfosRespectsValidCron(t *testing.T) {
	t.Parallel()

	confs := []*types.Conf{
		{
			Source:      types.Source{FRG: []types.GenRepo{{URL: "https://frg.example"}}},
			Destination: types.Destination{FRG: []types.GenRepo{{URL: "https://frg2.example"}}},
		},
		{
			Cron: "0 22 * * *",
		},
	}
	names := []string{"conf.yml #1", "conf.yml #2"}

	// When primary config has no cron, secondary configs are not scheduled and must not report CronSpec.
	infosNoCron := buildWebUIConfigInfos(confs, names, false)
	if len(infosNoCron) != 2 {
		t.Fatalf("len = %d, want 2", len(infosNoCron))
	}
	if infosNoCron[0].Sources != 1 || infosNoCron[0].Dests != 1 {
		t.Fatalf("FRG counts wrong: %+v", infosNoCron[0])
	}
	if infosNoCron[1].CronSpec != "" || infosNoCron[1].NextRun != "" {
		t.Fatalf("expected empty cron info when validcron is false, got %+v", infosNoCron[1])
	}

	// When validcron is true, CronSpec and NextRun are populated.
	infosCron := buildWebUIConfigInfos(confs, names, true)
	if infosCron[1].CronSpec != "0 22 * * *" || infosCron[1].NextRun == "" {
		t.Fatalf("expected populated cron info when validcron is true, got %+v", infosCron[1])
	}
}
