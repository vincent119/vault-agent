package infra

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	vault "github.com/hashicorp/vault/api"

	"vault-agent/internal/syncer/domain"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func newVaultTestClient(t *testing.T, status int, body string) *VaultClient {
	t.Helper()
	config := vault.DefaultConfig()
	config.Address = "http://vault.test"
	config.MaxRetries = 0
	config.HttpClient.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: status,
			Status:     http.StatusText(status),
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    request,
		}, nil
	})
	client, err := vault.NewClient(config)
	if err != nil {
		t.Fatalf("vault.NewClient() error = %v", err)
	}
	return &VaultClient{client: client, mountPath: "secret"}
}

type fakeVaultAuthenticator struct {
	calls atomic.Int32
	login func(context.Context, *vault.Client) (*vault.Secret, error)
}

func (f *fakeVaultAuthenticator) Login(ctx context.Context, client *vault.Client) (*vault.Secret, error) {
	f.calls.Add(1)
	if f.login != nil {
		return f.login(ctx, client)
	}
	return &vault.Secret{Auth: &vault.SecretAuth{ClientToken: "new-token"}}, nil
}

func TestVaultClient_ClassifiesRetryableStatuses(t *testing.T) {
	tests := []struct {
		status int
		want   error
	}{
		{status: http.StatusNotFound, want: domain.ErrSecretNotFound},
		{status: http.StatusRequestTimeout, want: domain.ErrSecretFetchRetryable},
		{status: http.StatusPreconditionFailed, want: domain.ErrSecretFetchRetryable},
		{status: http.StatusTooManyRequests, want: domain.ErrSecretFetchRetryable},
		{status: http.StatusInternalServerError, want: domain.ErrSecretFetchRetryable},
		{status: http.StatusBadGateway, want: domain.ErrSecretFetchRetryable},
		{status: http.StatusServiceUnavailable, want: domain.ErrSecretFetchRetryable},
		{status: http.StatusGatewayTimeout, want: domain.ErrSecretFetchRetryable},
		{status: http.StatusUnauthorized, want: domain.ErrSecretFetchFailed},
		{status: http.StatusForbidden, want: domain.ErrSecretFetchFailed},
	}
	for _, tt := range tests {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			client := newVaultTestClient(t, tt.status, `{"errors":["safe"]}`)
			_, err := client.FetchSecret(t.Context(), "team/app", nil)
			if !errors.Is(err, tt.want) {
				t.Fatalf("FetchSecret() error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestVaultClient_CoalescesConcurrentKubernetesReauthentication(t *testing.T) {
	config := vault.DefaultConfig()
	config.Address = "http://vault.test"
	config.MaxRetries = 0
	config.HttpClient.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		status := http.StatusForbidden
		body := `{"errors":["permission denied"]}`
		if request.Header.Get("X-Vault-Token") == "new-token" {
			status = http.StatusOK
			body = `{"data":{"data":{"key":"value"}}}`
		}
		return &http.Response{
			StatusCode: status,
			Status:     http.StatusText(status),
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    request,
		}, nil
	})
	client, err := vault.NewClient(config)
	if err != nil {
		t.Fatalf("vault.NewClient() error = %v", err)
	}
	client.SetToken("old-token")
	authenticator := &fakeVaultAuthenticator{}
	vaultClient := &VaultClient{client: client, mountPath: "secret", k8sAuth: authenticator}

	const callers = 20
	errorsCh := make(chan error, callers)
	for i := 0; i < callers; i++ {
		go func() {
			result, fetchErr := vaultClient.FetchSecret(t.Context(), "team/app", []string{"key"})
			if fetchErr == nil && result["key"] != "value" {
				fetchErr = errors.New("unexpected secret value")
			}
			errorsCh <- fetchErr
		}()
	}
	for i := 0; i < callers; i++ {
		if fetchErr := <-errorsCh; fetchErr != nil {
			t.Fatalf("concurrent FetchSecret() error = %v", fetchErr)
		}
	}
	if calls := authenticator.calls.Load(); calls != 1 {
		t.Fatalf("Kubernetes login calls = %d, want 1", calls)
	}
}

func TestVaultClient_ReauthenticationRetriesReadOnlyOnce(t *testing.T) {
	config := vault.DefaultConfig()
	config.Address = "http://vault.test"
	config.MaxRetries = 0
	var requests atomic.Int32
	config.HttpClient.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requests.Add(1)
		return &http.Response{
			StatusCode: http.StatusForbidden,
			Status:     http.StatusText(http.StatusForbidden),
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"errors":["permission denied"]}`)),
			Request:    request,
		}, nil
	})
	client, err := vault.NewClient(config)
	if err != nil {
		t.Fatalf("vault.NewClient() error = %v", err)
	}
	client.SetToken("old-token")
	authenticator := &fakeVaultAuthenticator{}
	vaultClient := &VaultClient{client: client, mountPath: "secret", k8sAuth: authenticator}

	_, err = vaultClient.FetchSecret(t.Context(), "team/app", nil)
	if !errors.Is(err, domain.ErrSecretFetchFailed) || errors.Is(err, domain.ErrSecretFetchRetryable) {
		t.Fatalf("FetchSecret() error = %v, want permanent failure", err)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("Vault secret read requests = %d, want 2", got)
	}
	if got := authenticator.calls.Load(); got != 1 {
		t.Fatalf("Kubernetes login calls = %d, want 1", got)
	}
}

func TestVaultClient_ReauthenticationWaiterCancellationIsIndependent(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	authenticator := &fakeVaultAuthenticator{login: func(ctx context.Context, _ *vault.Client) (*vault.Secret, error) {
		close(started)
		select {
		case <-release:
			return &vault.Secret{Auth: &vault.SecretAuth{ClientToken: "new-token"}}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	config := vault.DefaultConfig()
	config.Address = "http://vault.test"
	client, err := vault.NewClient(config)
	if err != nil {
		t.Fatalf("vault.NewClient() error = %v", err)
	}
	vaultClient := &VaultClient{client: client, mountPath: "secret", k8sAuth: authenticator}
	firstCtx, cancelFirst := context.WithCancel(t.Context())
	firstDone := make(chan error, 1)
	secondDone := make(chan error, 1)
	go func() { firstDone <- vaultClient.ensureReauthenticated(firstCtx, 0) }()
	<-started
	go func() { secondDone <- vaultClient.ensureReauthenticated(t.Context(), 0) }()
	waitForReauthWaiters(t, vaultClient, 2)

	cancelFirst()
	if err := <-firstDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("first re-auth waiter error = %v, want canceled", err)
	}
	close(release)
	if err := <-secondDone; err != nil {
		t.Fatalf("second re-auth waiter error = %v", err)
	}
	if got := authenticator.calls.Load(); got != 1 {
		t.Fatalf("Kubernetes login calls = %d, want 1", got)
	}
}

func waitForReauthWaiters(t *testing.T, client *VaultClient, want int) {
	t.Helper()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		client.authMu.Lock()
		got := 0
		if client.reauth != nil {
			got = client.reauth.waiters
		}
		client.authMu.Unlock()
		if got == want {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("re-auth waiter count = %d, want %d", got, want)
		case <-ticker.C:
		}
	}
}

func TestVaultClient_FetchSecretRedactsBackendError(t *testing.T) {
	marker := "customer-production-database"
	client := newVaultTestClient(t, http.StatusInternalServerError, `{"errors":["`+marker+`"]}`)
	_, err := client.FetchSecret(context.Background(), marker, []string{"database_password"})
	if !errors.Is(err, domain.ErrSecretFetchFailed) {
		t.Fatalf("FetchSecret() error = %v, want secret fetch failure", err)
	}
	if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), "database_password") {
		t.Fatalf("FetchSecret() error exposes a sensitive marker: %v", err)
	}
}

func TestVaultClient_FetchSecretMissingValuePreservesNotFoundSentinel(t *testing.T) {
	client := newVaultTestClient(t, http.StatusOK, `{"data":{"data":{"available":"value"}}}`)
	_, err := client.FetchSecret(context.Background(), "customer/production", []string{"missing"})
	if !errors.Is(err, domain.ErrSecretNotFound) {
		t.Fatalf("FetchSecret() error = %v, want secret not found", err)
	}
}
