package application

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"vault-agent/internal/syncer/domain"
)

type fakePolicyTicker struct {
	ch      chan time.Time
	stopped bool
}

func (t *fakePolicyTicker) Chan() <-chan time.Time { return t.ch }
func (t *fakePolicyTicker) Stop()                  { t.stopped = true }

func writePolicySnapshot(t *testing.T, pathPrefix string) *domain.PolicySnapshot {
	t.Helper()
	file := filepath.Join(t.TempDir(), "policy.yaml")
	content := "version: v1\nwebhook_rules:\n  - id: access\n    namespaces: [team-a]\n    service_accounts: [app]\n    resources:\n      - backend: vault\n        path_prefixes: [" + pathPrefix + "]\nsync_rules: []\n"
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := domain.LoadPolicySnapshot(file, "")
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func writeEmptyPolicySnapshot(t *testing.T) *domain.PolicySnapshot {
	t.Helper()
	file := filepath.Join(t.TempDir(), "deny-all.yaml")
	if err := os.WriteFile(file, []byte("version: v1\nwebhook_rules: []\nsync_rules: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := domain.LoadPolicySnapshot(file, "")
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestPolicyReloader_PublishesValidPolicyAndSkipsUnchanged(t *testing.T) {
	initial := writePolicySnapshot(t, "old/")
	next := writePolicySnapshot(t, "new/")
	authorizer := domain.NewReloadablePolicyAuthorizer(initial)
	reloader := NewPolicyReloader("policy.yaml", "", time.Second, authorizer)
	reloader.loadSnapshot = func(_, _ string) (*domain.PolicySnapshot, error) { return next, nil }
	reloader.now = func() time.Time { return time.Unix(123, 0) }

	reloader.reloadOnce(context.Background())
	if authorizer.Generation() != 2 {
		t.Fatalf("generation = %d, want 2", authorizer.Generation())
	}
	identity := domain.WorkloadIdentity{Namespace: "team-a", ServiceAccount: "app"}
	if authorizer.AuthorizeWebhook(identity, domain.SecretRef{Backend: "vault", Path: "old/value"}).Allowed {
		t.Fatal("reload must not retain old path authorization")
	}
	if !authorizer.AuthorizeWebhook(identity, domain.SecretRef{Backend: "vault", Path: "new/value"}).Allowed {
		t.Fatal("reload must allow the new path")
	}

	reloader.reloadOnce(context.Background())
	if authorizer.Generation() != 2 {
		t.Fatalf("unchanged content must not advance generation, got %d", authorizer.Generation())
	}
}

func TestPolicyReloader_InvalidCandidateKeepsLastKnownGood(t *testing.T) {
	for name, loadErr := range map[string]error{
		"invalid candidate": errors.New("sensitive-policy-marker"),
		"source changed":    domain.ErrPolicySourceChanged,
	} {
		t.Run(name, func(t *testing.T) {
			authorizer := domain.NewReloadablePolicyAuthorizer(writePolicySnapshot(t, "old/"))
			reloader := NewPolicyReloader("policy.yaml", "", time.Second, authorizer)
			reloader.loadSnapshot = func(_, _ string) (*domain.PolicySnapshot, error) {
				return nil, loadErr
			}

			reloader.reloadOnce(context.Background())
			if authorizer.Generation() != 1 {
				t.Fatalf("generation after failed reload = %d, want 1", authorizer.Generation())
			}
		})
	}
}

func TestPolicyReloader_EmptyRuleSetsPublishDenyAll(t *testing.T) {
	authorizer := domain.NewReloadablePolicyAuthorizer(writePolicySnapshot(t, "old/"))
	reloader := NewPolicyReloader("policy.yaml", "", time.Second, authorizer)
	reloader.loadSnapshot = func(_, _ string) (*domain.PolicySnapshot, error) {
		return writeEmptyPolicySnapshot(t), nil
	}

	reloader.reloadOnce(context.Background())
	identity := domain.WorkloadIdentity{Namespace: "team-a", ServiceAccount: "app"}
	if authorizer.AuthorizeWebhook(identity, domain.SecretRef{Backend: "vault", Path: "old/value"}).Allowed {
		t.Fatal("empty rule sets must publish a deny-all generation")
	}
	if authorizer.Generation() != 2 {
		t.Fatalf("deny-all generation = %d, want 2", authorizer.Generation())
	}
}

func TestPolicyReloader_RunStopsWithContext(t *testing.T) {
	authorizer := domain.NewReloadablePolicyAuthorizer(writePolicySnapshot(t, "old/"))
	reloader := NewPolicyReloader("policy.yaml", "", time.Second, authorizer)
	ticker := &fakePolicyTicker{ch: make(chan time.Time)}
	reloader.newTicker = func(time.Duration) policyTicker { return ticker }

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		reloader.Run(ctx)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("policy reloader did not stop after context cancellation")
	}
	if !ticker.stopped {
		t.Fatal("policy ticker must stop")
	}
}

func TestRealPolicyTicker_ExposesTickerChannel(t *testing.T) {
	ticker := time.NewTicker(time.Hour)
	t.Cleanup(ticker.Stop)
	wrapped := realPolicyTicker{Ticker: ticker}
	if wrapped.Chan() != ticker.C {
		t.Fatal("Chan() did not expose the underlying ticker channel")
	}
}
