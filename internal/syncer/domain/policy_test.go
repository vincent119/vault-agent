package domain

import (
	"os"
	"path/filepath"
	"strings"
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
		t.Fatal("預期允許同 namespace path")
	}
	if a.AuthorizeWebhook(identity, SecretRef{Backend: "vault", Path: "teams/team-b/db"}).Allowed {
		t.Fatal("不得允許跨 namespace path")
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
		t.Fatalf("同 namespace path 應允許，決策 = %+v", decision)
	}
	decision := authorizer.AuthorizeSync("team-a", SecretRef{
		Backend: "vault",
		Path:    "teams/team-b/database",
	})
	if decision.Allowed {
		t.Fatal("跨 namespace path 不得允許")
	}
	if strings.Contains(decision.Reason, "team-a") || strings.Contains(decision.Reason, "team-b") {
		t.Fatalf("拒絕理由不得包含敏感 path 資訊，實際 = %q", decision.Reason)
	}
}

func TestVaultPathMatcher_DelimiterBoundary(t *testing.T) {
	if pathAllowed("vault", "teams/team-a/", "teams/team-ab/db") {
		t.Fatal("相似字首不得通過")
	}
	if pathAllowed("vault", "teams/team-a/", "teams/team-a/../team-b") {
		t.Fatal("traversal segment 不得通過")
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
		t.Fatal("單檔與目錄應產生相同決策")
	}
}

func TestPolicyLoader_ConflictingSourcesAndDuplicateRuleIDsFailClosed(t *testing.T) {
	if _, err := LoadPolicy("a", "b"); err == nil {
		t.Fatal("來源衝突應失敗")
	}
	root := t.TempDir()
	content := "version: v1\nwebhook_rules:\n  - id: duplicate\n    namespaces: [team-a]\n    service_accounts: [app]\n    resources:\n      - backend: vault\n        path_prefixes: [teams/team-a/]\n"
	for _, name := range []string{"01.yaml", "02.yaml"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := LoadPolicy("", root); err == nil {
		t.Fatal("重複 rule id 應失敗")
	}
}
