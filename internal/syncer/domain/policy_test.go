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

func validTestPolicy() *Policy {
	return &Policy{
		Version: "v1",
		WebhookRules: []PolicyRule{{
			ID:              "webhook",
			Namespaces:      []string{"team-a"},
			ServiceAccounts: []string{"app"},
			Resources:       []ResourceRule{{Backend: "vault", PathPrefixes: []string{"teams/team-a"}}},
		}},
	}
}

func TestPolicyValidate_RejectsInvalidSecurityBoundaries(t *testing.T) {
	tests := []struct {
		name      string
		mutate    func(*Policy) *Policy
		wantError string
	}{
		{name: "nil policy", mutate: func(*Policy) *Policy { return nil }, wantError: "policy version must be v1"},
		{
			name: "invalid version with source",
			mutate: func(policy *Policy) *Policy {
				policy.Version = "v2"
				policy.sourceFile = "policy.yaml"
				return policy
			},
			wantError: "policy.yaml: policy version must be v1",
		},
		{
			name: "empty rule ID",
			mutate: func(policy *Policy) *Policy {
				policy.WebhookRules[0].ID = ""
				return policy
			},
			wantError: "policy rule ID must not be empty",
		},
		{
			name: "missing namespace",
			mutate: func(policy *Policy) *Policy {
				policy.WebhookRules[0].Namespaces = nil
				return policy
			},
			wantError: "must define a namespace",
		},
		{
			name: "empty namespace glob",
			mutate: func(policy *Policy) *Policy {
				policy.WebhookRules[0].Namespaces = nil
				policy.WebhookRules[0].NamespaceGlobs = []string{""}
				return policy
			},
			wantError: "invalid namespace glob",
		},
		{
			name: "unsafe namespace glob",
			mutate: func(policy *Policy) *Policy {
				policy.WebhookRules[0].Namespaces = nil
				policy.WebhookRules[0].NamespaceGlobs = []string{"team/[ab]"}
				return policy
			},
			wantError: "invalid namespace glob",
		},
		{
			name: "missing resources",
			mutate: func(policy *Policy) *Policy {
				policy.WebhookRules[0].Resources = nil
				return policy
			},
			wantError: "must define resources",
		},
		{
			name: "invalid backend",
			mutate: func(policy *Policy) *Policy {
				policy.WebhookRules[0].Resources[0].Backend = "gcp"
				return policy
			},
			wantError: "invalid backend",
		},
		{
			name: "missing path rule",
			mutate: func(policy *Policy) *Policy {
				policy.WebhookRules[0].Resources[0].PathPrefixes = nil
				return policy
			},
			wantError: "must define a path rule",
		},
		{
			name: "template missing namespace placeholder",
			mutate: func(policy *Policy) *Policy {
				policy.WebhookRules[0].Resources[0].PathPrefixes = nil
				policy.WebhookRules[0].Resources[0].PathPrefixTemplates = []string{"teams/static"}
				return policy
			},
			wantError: "invalid path template",
		},
		{
			name: "template contains unknown placeholder",
			mutate: func(policy *Policy) *Policy {
				policy.WebhookRules[0].Resources[0].PathPrefixes = nil
				policy.WebhookRules[0].Resources[0].PathPrefixTemplates = []string{"teams/{{namespace}}/{{serviceaccount}}"}
				return policy
			},
			wantError: "invalid path template",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			policy := tt.mutate(validTestPolicy())
			err := policy.Validate()
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("Validate() error = %v, want substring %q", err, tt.wantError)
			}
		})
	}
}

func TestKeysAllowed(t *testing.T) {
	tests := []struct {
		name      string
		allowed   []string
		requested []string
		want      bool
	}{
		{name: "unrestricted", requested: []string{"password"}, want: true},
		{name: "restricted without requested keys", allowed: []string{"password"}, want: false},
		{name: "single allowed key", allowed: []string{"username", "password"}, requested: []string{"password"}, want: true},
		{name: "all requested keys allowed", allowed: []string{"username", "password"}, requested: []string{"username", "password"}, want: true},
		{name: "one requested key denied", allowed: []string{"username"}, requested: []string{"username", "password"}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := keysAllowed(tt.allowed, tt.requested); got != tt.want {
				t.Fatalf("keysAllowed(%v, %v) = %v, want %v", tt.allowed, tt.requested, got, tt.want)
			}
		})
	}
}

func TestPathAllowed_SecurityBoundaries(t *testing.T) {
	tests := []struct {
		name      string
		backend   string
		prefix    string
		requested string
		want      bool
	}{
		{name: "vault exact path", backend: "vault", prefix: "teams/team-a/", requested: "teams/team-a", want: true},
		{name: "vault child path", backend: "vault", prefix: "teams/team-a", requested: "teams/team-a/database", want: true},
		{name: "vault absolute prefix", backend: "vault", prefix: "/teams/team-a", requested: "teams/team-a", want: false},
		{name: "vault empty segment", backend: "vault", prefix: "teams//team-a", requested: "teams/team-a", want: false},
		{name: "vault dot segment", backend: "vault", prefix: "teams/./team-a", requested: "teams/team-a", want: false},
		{name: "vault control character", backend: "vault", prefix: "teams/team-a", requested: "teams/team-a\n/database", want: false},
		{name: "aws exact path", backend: "aws", prefix: "teams/team-a/", requested: " teams/team-a ", want: true},
		{name: "aws child path", backend: "aws", prefix: "teams/team-a", requested: "teams/team-a/database", want: true},
		{name: "aws similar prefix", backend: "aws", prefix: "teams/team-a", requested: "teams/team-ab", want: false},
		{name: "aws empty prefix", backend: "aws", prefix: " ", requested: "teams/team-a", want: false},
		{name: "aws empty path", backend: "aws", prefix: "teams/team-a", requested: " ", want: false},
		{name: "aws control character", backend: "aws", prefix: "teams/team-a", requested: "teams/team-a\t/database", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pathAllowed(tt.backend, tt.prefix, tt.requested); got != tt.want {
				t.Fatalf("pathAllowed(%q, %q, %q) = %v, want %v", tt.backend, tt.prefix, tt.requested, got, tt.want)
			}
		})
	}
}

func TestAuthorizer_DeniesMismatchedIdentityAndResource(t *testing.T) {
	policy := validTestPolicy()
	authorizer := NewPolicyAuthorizer(policy)
	tests := []struct {
		name     string
		identity WorkloadIdentity
		ref      SecretRef
	}{
		{name: "namespace mismatch", identity: WorkloadIdentity{Namespace: "team-b", ServiceAccount: "app"}, ref: SecretRef{Backend: "vault", Path: "teams/team-a"}},
		{name: "service account mismatch", identity: WorkloadIdentity{Namespace: "team-a", ServiceAccount: "other"}, ref: SecretRef{Backend: "vault", Path: "teams/team-a"}},
		{name: "backend mismatch", identity: WorkloadIdentity{Namespace: "team-a", ServiceAccount: "app"}, ref: SecretRef{Backend: "aws", Path: "teams/team-a"}},
		{name: "key mismatch", identity: WorkloadIdentity{Namespace: "team-a", ServiceAccount: "app"}, ref: SecretRef{Backend: "vault", Path: "teams/team-a", Keys: []string{"password"}}},
	}
	policy.WebhookRules[0].Resources[0].Keys = []string{"username"}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			decision := authorizer.AuthorizeWebhook(tt.identity, tt.ref)
			if decision.Allowed || decision.Reason != "no_matching_rule" {
				t.Fatalf("AuthorizeWebhook() decision = %+v, want deny", decision)
			}
		})
	}
}

func TestReloadablePolicyAuthorizer_Uninitialized(t *testing.T) {
	var nilAuthorizer *ReloadablePolicyAuthorizer
	emptyAuthorizer := &ReloadablePolicyAuthorizer{}
	for name, authorizer := range map[string]*ReloadablePolicyAuthorizer{
		"nil":   nilAuthorizer,
		"empty": emptyAuthorizer,
	} {
		t.Run(name, func(t *testing.T) {
			webhookDecision := authorizer.AuthorizeWebhook(WorkloadIdentity{}, SecretRef{})
			if webhookDecision.Allowed || webhookDecision.Reason != "policy authorizer is not initialized" {
				t.Fatalf("AuthorizeWebhook() decision = %+v, want uninitialized deny", webhookDecision)
			}
			syncDecision := authorizer.AuthorizeSync("team-a", SecretRef{})
			if syncDecision.Allowed || syncDecision.Reason != "policy authorizer is not initialized" {
				t.Fatalf("AuthorizeSync() decision = %+v, want uninitialized deny", syncDecision)
			}
		})
	}
	if generation := emptyAuthorizer.Generation(); generation != 0 {
		t.Fatalf("Generation() = %d, want 0", generation)
	}
}
