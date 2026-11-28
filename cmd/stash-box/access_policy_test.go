package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stashapp/stash-box/internal/config"
)

func writePolicyTestConfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stash-box.yml")
	y := `jwt_secret_key: keepme
session_store_key: sessionkeep
instance_id: test-id
public_access: false
age_gate: interstitial
access:
  enabled: true
  forced_tier: -1
  activity_signal: writes
  window_days: 30
  dwell_days: 7
`
	if err := os.WriteFile(path, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func candidatePolicy(t *testing.T, path string) config.AccessPolicy {
	t.Helper()
	if err := initAccessExplainConfig(path); err != nil {
		t.Fatal(err)
	}
	p := config.AccessPolicyFromConfig()
	p.PublicAccess = true
	return p
}

func TestAccessImportDryRunDoesNotWrite(t *testing.T) {
	path := writePolicyTestConfig(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	p := candidatePolicy(t, path)

	var out bytes.Buffer
	if err := executeAccessImport(path, p, false, &out); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("dry-run rewrote the config file")
	}
	if !strings.Contains(out.String(), "--- current") || !strings.Contains(out.String(), "+++ candidate") {
		t.Fatalf("dry-run output lacked review labels: %s", out.String())
	}
	if strings.Contains(out.String(), "keepme") || strings.Contains(out.String(), "sessionkeep") {
		t.Fatal("dry-run printed a secret")
	}
}

func TestAccessImportApplyPreservesSecrets(t *testing.T) {
	path := writePolicyTestConfig(t)
	p := candidatePolicy(t, path)

	var out bytes.Buffer
	if err := executeAccessImport(path, p, true, &out); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(written), "jwt_secret_key: keepme") ||
		!strings.Contains(string(written), "session_store_key: sessionkeep") {
		t.Fatal("apply changed a secret value")
	}
	if !strings.Contains(string(written), "public_access: true") {
		t.Fatal("apply did not change the policy key")
	}
	matches, err := filepath.Glob(path + ".pre-access-import-*")
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected one backup, got %v (%v)", matches, err)
	}
	backup, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(backup), "public_access: false") {
		t.Fatal("backup was not the pre-import config")
	}
}

func TestAccessImportRefusesBadPolicyBeforeBackup(t *testing.T) {
	path := writePolicyTestConfig(t)
	p := candidatePolicy(t, path)
	p.AgeGate = "bogus"

	if err := executeAccessImport(path, p, true, &bytes.Buffer{}); err == nil {
		t.Fatal("invalid policy was accepted")
	}
	matches, err := filepath.Glob(path + ".pre-access-import-*")
	if err != nil || len(matches) != 0 {
		t.Fatalf("backup created before validation: %v (%v)", matches, err)
	}
}
