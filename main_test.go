package main

import (
	"os"
	"strings"
	"testing"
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
