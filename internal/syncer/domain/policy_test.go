package domain

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAuthorizer_NamespaceGlobAndPathTemplateIsolation(t *testing.T) {
	p := &Policy{Version: "v1", WebhookRules: []PolicyRule{{
		ID: "tenant", NamespaceGlobs: []string{"team-*"}, ServiceAccounts: []string{"app"},
		Resources: []ResourceRule{{Backend: "vault", PathPrefixTemplates: []string{"teams/{{namespace}}/"}}},
	}}}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	a := NewPolicyAuthorizer(p)
	identity := WorkloadIdentity{Namespace: "team-a", ServiceAccount: "app"}
	if !a.AuthorizeWebhook(identity, SecretRef{Backend: "vault", Path: "teams/team-a/db"}).Allowed {
		t.Fatal("same-namespace path must be allowed")
	}
	if a.AuthorizeWebhook(identity, SecretRef{Backend: "vault", Path: "teams/team-b/db"}).Allowed {
		t.Fatal("cross-namespace path must be denied")
	}
}

func TestAuthorizer_SyncPathTemplateRejectsCrossNamespace(t *testing.T) {
	p := &Policy{Version: "v1", SyncRules: []PolicyRule{{
		ID:             "tenant-sync",
		NamespaceGlobs: []string{"team-*"},
		Resources: []ResourceRule{{
			Backend:             "vault",
			PathPrefixTemplates: []string{"teams/{{namespace}}/"},
		}},
	}}}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	authorizer := NewPolicyAuthorizer(p)
	if decision := authorizer.AuthorizeSync("team-a", SecretRef{
		Backend: "vault",
		Path:    "teams/team-a/database",
	}); !decision.Allowed {
		t.Fatalf("same-namespace path must be allowed, decision = %+v", decision)
	}
	decision := authorizer.AuthorizeSync("team-a", SecretRef{
		Backend: "vault",
		Path:    "teams/team-b/database",
	})
	if decision.Allowed {
		t.Fatal("cross-namespace path must be denied")
	}
	if strings.Contains(decision.Reason, "team-a") || strings.Contains(decision.Reason, "team-b") {
		t.Fatalf("denial reason must not expose sensitive path data, got %q", decision.Reason)
	}
}

func TestVaultPathMatcher_DelimiterBoundary(t *testing.T) {
	if pathAllowed("vault", "teams/team-a/", "teams/team-ab/db") {
		t.Fatal("similar path prefix must not match")
	}
	if pathAllowed("vault", "teams/team-a/", "teams/team-a/../team-b") {
		t.Fatal("path traversal segment must not match")
	}
}

func TestPolicyLoader_FileAndDirectoryProduceEquivalentPolicy(t *testing.T) {
	root := t.TempDir()
	content := "version: v1\nwebhook_rules:\n  - id: a\n    namespaces: [team-a]\n    service_accounts: [app]\n    resources:\n      - backend: vault\n        path_prefixes: [teams/team-a/]\n"
	file := filepath.Join(root, "all.yaml")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	fromFile, err := LoadPolicy(file, "")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "policies")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "01.yaml"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	fromDir, err := LoadPolicy("", dir)
	if err != nil {
		t.Fatal(err)
	}
	ref := SecretRef{Backend: "vault", Path: "teams/team-a/db"}
	id := WorkloadIdentity{Namespace: "team-a", ServiceAccount: "app"}
	if NewPolicyAuthorizer(fromFile).AuthorizeWebhook(id, ref) != NewPolicyAuthorizer(fromDir).AuthorizeWebhook(id, ref) {
		t.Fatal("file and directory sources must produce the same decision")
	}
}

func TestPolicyLoader_ConflictingSourcesAndDuplicateRuleIDsFailClosed(t *testing.T) {
	if _, err := LoadPolicy("a", "b"); err == nil {
		t.Fatal("conflicting policy sources must fail")
	}
	root := t.TempDir()
	content := "version: v1\nwebhook_rules:\n  - id: duplicate\n    namespaces: [team-a]\n    service_accounts: [app]\n    resources:\n      - backend: vault\n        path_prefixes: [teams/team-a/]\n"
	for _, name := range []string{"01.yaml", "02.yaml"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := LoadPolicy("", root)
	if err == nil {
		t.Fatal("duplicate rule ID must fail")
	}
	for _, want := range []string{"02.yaml webhook_rules[1]", "01.yaml webhook_rules[0]"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want substring %q", err, want)
		}
	}
}

func TestPolicyLoader_ErrorIncludesLocationWithoutResourceValues(t *testing.T) {
	const sensitiveMarker = "customer-production-secret-path"
	root := t.TempDir()
	file := filepath.Join(root, "invalid.yaml")
	content := "version: v1\nwebhook_rules:\n  - id: invalid\n    namespaces: [team-a]\n    resources:\n      - backend: unsupported\n        path_prefixes: [" + sensitiveMarker + "]\n"
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := LoadPolicy(file, "")
	if err == nil {
		t.Fatal("invalid backend must fail validation")
	}
	for _, want := range []string{"invalid.yaml", "webhook_rules[0]", "invalid backend"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want substring %q", err, want)
		}
	}
	if strings.Contains(err.Error(), sensitiveMarker) {
		t.Fatalf("error must not contain policy resource value: %q", err)
	}
}

func TestPolicySnapshot_DeterministicContentIdentity(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first.yaml")
	second := filepath.Join(root, "second.yaml")
	content := []byte("version: v1\nwebhook_rules: []\nsync_rules: []\n")
	if err := os.WriteFile(first, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, content, 0o600); err != nil {
		t.Fatal(err)
	}

	firstSnapshot, err := LoadPolicySnapshot(first, "")
	if err != nil {
		t.Fatal(err)
	}
	secondSnapshot, err := LoadPolicySnapshot(second, "")
	if err != nil {
		t.Fatal(err)
	}
	if !firstSnapshot.SameContent(secondSnapshot) {
		t.Fatal("identical policy content must have the same content identity")
	}
}

func TestPolicySnapshot_EmptyRulesAreValidButEmptyDirectoryFails(t *testing.T) {
	root := t.TempDir()
	if _, err := LoadPolicySnapshot("", root); err == nil {
		t.Fatal("empty policy directory must fail to load")
	}

	file := filepath.Join(root, "deny-all.yaml")
	if err := os.WriteFile(file, []byte("version: v1\nwebhook_rules: []\nsync_rules: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := LoadPolicySnapshot(file, "")
	if err != nil {
		t.Fatal(err)
	}
	authorizer := NewReloadablePolicyAuthorizer(snapshot)
	if authorizer.AuthorizeWebhook(WorkloadIdentity{Namespace: "team-a", ServiceAccount: "app"}, SecretRef{Backend: "vault", Path: "secret/data"}).Allowed {
		t.Fatal("policy with empty rules must deny all webhook access")
	}
}

func TestPolicySnapshot_SourceChangesDuringLoad(t *testing.T) {
	files := []policySourceFile{{name: "policy.yaml", data: []byte("version: v1\nwebhook_rules: []\nsync_rules: []\n")}}
	calls := 0
	reader := func(_, _ string) ([]policySourceFile, [sha256.Size]byte, error) {
		calls++
		fingerprint := fingerprintPolicySource(files, false)
		if calls == 2 {
			fingerprint[0] ^= 0xff
		}
		return files, fingerprint, nil
	}

	if _, err := loadPolicySnapshot("policy.yaml", "", reader); !errors.Is(err, ErrPolicySourceChanged) {
		t.Fatalf("source change error = %v, want ErrPolicySourceChanged", err)
	}
}

func TestReloadablePolicyAuthorizer_PublishAndUnchanged(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "policy.yaml")
	write := func(path string) {
		t.Helper()
		content := "version: v1\nwebhook_rules:\n  - id: access\n    namespaces: [team-a]\n    service_accounts: [app]\n    resources:\n      - backend: vault\n        path_prefixes: [" + path + "]\nsync_rules: []\n"
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write("old/")
	initial, err := LoadPolicySnapshot(file, "")
	if err != nil {
		t.Fatal(err)
	}
	authorizer := NewReloadablePolicyAuthorizer(initial)
	if generation, changed := authorizer.Publish(initial); changed || generation != 1 {
		t.Fatalf("unchanged publish = (%d, %t), want (1, false)", generation, changed)
	}

	write("new/")
	next, err := LoadPolicySnapshot(file, "")
	if err != nil {
		t.Fatal(err)
	}
	if generation, changed := authorizer.Publish(next); !changed || generation != 2 {
		t.Fatalf("new content publish = (%d, %t), want (2, true)", generation, changed)
	}
	identity := WorkloadIdentity{Namespace: "team-a", ServiceAccount: "app"}
	if authorizer.AuthorizeWebhook(identity, SecretRef{Backend: "vault", Path: "old/value"}).Allowed {
		t.Fatal("new generation must not retain old path authorization")
	}
	if !authorizer.AuthorizeWebhook(identity, SecretRef{Backend: "vault", Path: "new/value"}).Allowed {
		t.Fatal("new generation must allow the new path")
	}
}

func TestReloadablePolicyAuthorizer_ConcurrentPublishAndAuthorize(t *testing.T) {
	root := t.TempDir()
	load := func(name, path string) *PolicySnapshot {
		t.Helper()
		file := filepath.Join(root, name)
		content := "version: v1\nwebhook_rules:\n  - id: webhook\n    namespaces: [team-a]\n    service_accounts: [app]\n    resources:\n      - backend: vault\n        path_prefixes: [" + path + "]\nsync_rules:\n  - id: sync\n    namespaces: [team-a]\n    resources:\n      - backend: vault\n        path_prefixes: [" + path + "]\n"
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		snapshot, err := LoadPolicySnapshot(file, "")
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}

	first := load("first.yaml", "first/")
	second := load("second.yaml", "second/")
	authorizer := NewReloadablePolicyAuthorizer(first)
	identity := WorkloadIdentity{Namespace: "team-a", ServiceAccount: "app"}
	var workers sync.WaitGroup
	for range 8 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for range 500 {
				_ = authorizer.AuthorizeWebhook(identity, SecretRef{Backend: "vault", Path: "first/value"})
				_ = authorizer.AuthorizeSync("team-a", SecretRef{Backend: "vault", Path: "second/value"})
			}
		}()
	}
	for range 500 {
		_, _ = authorizer.Publish(second)
		_, _ = authorizer.Publish(first)
	}
	workers.Wait()
}
