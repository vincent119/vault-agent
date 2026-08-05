package infra

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

type fakeVaultAuthFactory struct {
	calls         atomic.Int32
	authenticator vaultKubernetesAuthenticator
	err           error
}

func (f *fakeVaultAuthFactory) New(context.Context) (vaultKubernetesAuthenticator, error) {
	f.calls.Add(1)
	if f.err != nil {
		return nil, f.err
	}
	return f.authenticator, nil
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

func TestNewVaultClient(t *testing.T) {
	t.Run("default mount", func(t *testing.T) {
		client, err := NewVaultClient("http://vault.test", "test-token", "")
		if err != nil {
			t.Fatalf("NewVaultClient() error = %v", err)
		}
		if client.mountPath != "secret" || client.client.Token() != "test-token" {
			t.Fatalf("NewVaultClient() state = mount %q token %q", client.mountPath, client.client.Token())
		}
	})

	t.Run("configured mount", func(t *testing.T) {
		client, err := NewVaultClient("http://vault.test", "test-token", "kv")
		if err != nil {
			t.Fatalf("NewVaultClient() error = %v", err)
		}
		if client.mountPath != "kv" {
			t.Fatalf("mount path = %q, want kv", client.mountPath)
		}
	})

	t.Run("invalid address", func(t *testing.T) {
		client, err := NewVaultClient("://invalid", "test-token", "secret")
		if err == nil {
			t.Fatal("NewVaultClient() error = nil, want invalid address error")
		}
		if client != nil {
			t.Fatal("NewVaultClient() client must be nil after address failure")
		}
	})
}

func TestNewVaultClientWithK8sAuthFactory(t *testing.T) {
	tests := []struct {
		name          string
		factory       *fakeVaultAuthFactory
		mountPath     string
		wantErr       bool
		wantMountPath string
	}{
		{
			name:    "factory failure",
			factory: &fakeVaultAuthFactory{err: errors.New("factory failure")},
			wantErr: true,
		},
		{
			name: "login failure",
			factory: &fakeVaultAuthFactory{authenticator: &fakeVaultAuthenticator{login: func(context.Context, *vault.Client) (*vault.Secret, error) {
				return nil, errors.New("login failure")
			}}},
			wantErr: true,
		},
		{
			name: "nil login response",
			factory: &fakeVaultAuthFactory{authenticator: &fakeVaultAuthenticator{login: func(context.Context, *vault.Client) (*vault.Secret, error) {
				return nil, nil
			}}},
			wantErr: true,
		},
		{
			name: "login response without auth",
			factory: &fakeVaultAuthFactory{authenticator: &fakeVaultAuthenticator{login: func(context.Context, *vault.Client) (*vault.Secret, error) {
				return &vault.Secret{}, nil
			}}},
			wantErr: true,
		},
		{
			name: "login response without token",
			factory: &fakeVaultAuthFactory{authenticator: &fakeVaultAuthenticator{login: func(context.Context, *vault.Client) (*vault.Secret, error) {
				return &vault.Secret{Auth: &vault.SecretAuth{}}, nil
			}}},
			wantErr: true,
		},
		{
			name:          "success with default mount",
			factory:       &fakeVaultAuthFactory{authenticator: &fakeVaultAuthenticator{}},
			wantMountPath: "secret",
		},
		{
			name:          "success with configured mount",
			factory:       &fakeVaultAuthFactory{authenticator: &fakeVaultAuthenticator{}},
			mountPath:     "kv",
			wantMountPath: "kv",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, err := newVaultClientWithK8sAuthFactory(t.Context(), "http://vault.test", tt.mountPath, tt.factory)
			if (err != nil) != tt.wantErr {
				t.Fatalf("newVaultClientWithK8sAuthFactory() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				if client != nil {
					t.Fatal("client must be nil after Kubernetes authentication failure")
				}
				return
			}
			if client.mountPath != tt.wantMountPath || client.client.Token() != "new-token" || client.k8sAuthFactory != tt.factory {
				t.Fatalf("client state = mount %q token %q", client.mountPath, client.client.Token())
			}
		})
	}
}

type temporaryNetworkError struct{}

func (temporaryNetworkError) Error() string   { return "temporary network failure" }
func (temporaryNetworkError) Timeout() bool   { return true }
func (temporaryNetworkError) Temporary() bool { return true }

func TestClassifyVaultFetchError(t *testing.T) {
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	tests := []struct {
		name string
		ctx  context.Context
		err  error
		want error
	}{
		{name: "context canceled", ctx: canceledCtx, err: errors.New("backend failure"), want: context.Canceled},
		{name: "Vault not found sentinel", ctx: t.Context(), err: vault.ErrSecretNotFound, want: domain.ErrSecretNotFound},
		{name: "network error", ctx: t.Context(), err: temporaryNetworkError{}, want: domain.ErrSecretFetchRetryable},
		{name: "unknown error", ctx: t.Context(), err: errors.New("unknown"), want: domain.ErrSecretFetchFailed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := classifyVaultFetchError(tt.ctx, tt.err); !errors.Is(got, tt.want) {
				t.Fatalf("classifyVaultFetchError() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestVaultClient_FetchSecretValues(t *testing.T) {
	const body = `{"data":{"data":{"username":"app","password":"secret","port":5432}}}`
	tests := []struct {
		name    string
		keys    []string
		want    map[string]string
		wantErr error
	}{
		{name: "all string values", want: map[string]string{"username": "app", "password": "secret"}},
		{name: "selected value", keys: []string{"password"}, want: map[string]string{"password": "secret"}},
		{name: "missing value", keys: []string{"missing"}, wantErr: domain.ErrSecretNotFound},
		{name: "non-string value", keys: []string{"port"}, wantErr: domain.ErrSecretFetchFailed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := newVaultTestClient(t, http.StatusOK, body)
			got, err := client.FetchSecret(t.Context(), "team/app", tt.keys)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("FetchSecret() error = %v, want %v", err, tt.wantErr)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("FetchSecret() result length = %d, want %d", len(got), len(tt.want))
			}
			for key, wantValue := range tt.want {
				if got[key] != wantValue {
					t.Fatalf("FetchSecret()[%q] = %q, want %q", key, got[key], wantValue)
				}
			}
		})
	}
}

func TestVaultClient_FetchSecretMissingData(t *testing.T) {
	client := newVaultTestClient(t, http.StatusOK, `{"data":null}`)
	_, err := client.FetchSecret(t.Context(), "team/app", nil)
	if !errors.Is(err, domain.ErrSecretNotFound) {
		t.Fatalf("FetchSecret() error = %v, want secret not found", err)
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
	factory := &fakeVaultAuthFactory{authenticator: authenticator}
	vaultClient := &VaultClient{client: client, mountPath: "secret", k8sAuthFactory: factory}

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
	if calls := factory.calls.Load(); calls != 1 {
		t.Fatalf("Kubernetes auth factory calls = %d, want 1", calls)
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
	factory := &fakeVaultAuthFactory{authenticator: authenticator}
	vaultClient := &VaultClient{client: client, mountPath: "secret", k8sAuthFactory: factory}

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
	if got := factory.calls.Load(); got != 1 {
		t.Fatalf("Kubernetes auth factory calls = %d, want 1", got)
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
	factory := &fakeVaultAuthFactory{authenticator: authenticator}
	vaultClient := &VaultClient{client: client, mountPath: "secret", k8sAuthFactory: factory}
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
	if got := factory.calls.Load(); got != 1 {
		t.Fatalf("Kubernetes auth factory calls = %d, want 1", got)
	}
}

func TestVaultClient_ReauthenticationUsesRotatedServiceAccountToken(t *testing.T) {
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("test-token-a"), 0o600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}

	var loginTokens []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/v1/auth/test-auth/login":
			body, err := io.ReadAll(request.Body)
			if err != nil {
				t.Errorf("io.ReadAll() error = %v", err)
				writer.WriteHeader(http.StatusInternalServerError)
				return
			}
			var payload struct {
				JWT string `json:"jwt"`
			}
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Errorf("json.Unmarshal() error = %v", err)
				writer.WriteHeader(http.StatusBadRequest)
				return
			}
			loginTokens = append(loginTokens, payload.JWT)
			clientToken := "vault-token-a"
			if payload.JWT == "test-token-b" {
				clientToken = "vault-token-b"
			}
			_, _ = writer.Write([]byte(`{"auth":{"client_token":"` + clientToken + `"}}`))
		case "/v1/secret/data/team/app":
			if request.Header.Get("X-Vault-Token") != "vault-token-b" {
				writer.WriteHeader(http.StatusForbidden)
				_, _ = writer.Write([]byte(`{"errors":["permission denied"]}`))
				return
			}
			_, _ = writer.Write([]byte(`{"data":{"data":{"key":"value"}}}`))
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	factory := newFileVaultKubernetesAuthFactory("test-role", "test-auth", tokenPath)
	client, err := newVaultClientWithK8sAuthFactory(t.Context(), server.URL, "secret", factory)
	if err != nil {
		t.Fatalf("newVaultClientWithK8sAuthFactory() error = %v", err)
	}
	if err := os.WriteFile(tokenPath, []byte("test-token-b"), 0o600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}

	result, err := client.FetchSecret(t.Context(), "team/app", []string{"key"})
	if err != nil {
		t.Fatalf("FetchSecret() error = %v", err)
	}
	if result["key"] != "value" {
		t.Fatalf("FetchSecret() value = %q, want value", result["key"])
	}
	want := []string{"test-token-a", "test-token-b"}
	if len(loginTokens) != len(want) {
		t.Fatalf("login token count = %d, want %d", len(loginTokens), len(want))
	}
	for i := range want {
		if loginTokens[i] != want[i] {
			t.Fatalf("login token[%d] = %q, want %q", i, loginTokens[i], want[i])
		}
	}
}

func TestVaultClient_ReauthenticationFactoryFailureFailsClosed(t *testing.T) {
	const marker = "sensitive-token-path-marker"
	vaultClient := newVaultTestClient(t, http.StatusForbidden, `{"errors":["permission denied"]}`)
	vaultClient.client.SetToken("old-vault-token")
	factory := &fakeVaultAuthFactory{err: errors.New(marker)}
	vaultClient.k8sAuthFactory = factory

	for attempt := 1; attempt <= 2; attempt++ {
		_, err := vaultClient.FetchSecret(t.Context(), "team/app", nil)
		if !errors.Is(err, domain.ErrSecretFetchFailed) {
			t.Fatalf("FetchSecret() attempt %d error = %v, want secret fetch failure", attempt, err)
		}
		if strings.Contains(err.Error(), marker) {
			t.Fatalf("FetchSecret() error exposes a sensitive marker: %v", err)
		}
		if got := vaultClient.client.Token(); got != "old-vault-token" {
			t.Fatalf("Vault token after attempt %d = %q, want old token", attempt, got)
		}
		if got := vaultClient.currentTokenGeneration(); got != 0 {
			t.Fatalf("token generation after attempt %d = %d, want 0", attempt, got)
		}
	}
	if got := factory.calls.Load(); got != 2 {
		t.Fatalf("Kubernetes auth factory calls = %d, want 2", got)
	}
}

func TestVaultClient_ReauthenticationFailureDoesNotUpdateState(t *testing.T) {
	const marker = "sensitive-login-error-marker"
	tests := []struct {
		name  string
		login func(context.Context, *vault.Client) (*vault.Secret, error)
	}{
		{name: "login error", login: func(context.Context, *vault.Client) (*vault.Secret, error) {
			return nil, errors.New(marker)
		}},
		{name: "nil response", login: func(context.Context, *vault.Client) (*vault.Secret, error) {
			return nil, nil
		}},
		{name: "nil auth", login: func(context.Context, *vault.Client) (*vault.Secret, error) {
			return &vault.Secret{}, nil
		}},
		{name: "empty client token", login: func(context.Context, *vault.Client) (*vault.Secret, error) {
			return &vault.Secret{Auth: &vault.SecretAuth{}}, nil
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vaultClient := newVaultTestClient(t, http.StatusForbidden, `{"errors":["permission denied"]}`)
			vaultClient.client.SetToken("old-vault-token")
			authenticator := &fakeVaultAuthenticator{login: tt.login}
			vaultClient.k8sAuthFactory = &fakeVaultAuthFactory{authenticator: authenticator}

			_, err := vaultClient.FetchSecret(t.Context(), "team/app", nil)
			if !errors.Is(err, domain.ErrSecretFetchFailed) {
				t.Fatalf("FetchSecret() error = %v, want secret fetch failure", err)
			}
			if strings.Contains(err.Error(), marker) {
				t.Fatalf("FetchSecret() error exposes a sensitive marker: %v", err)
			}
			if got := vaultClient.client.Token(); got != "old-vault-token" {
				t.Fatalf("Vault token = %q, want old token", got)
			}
			if got := vaultClient.currentTokenGeneration(); got != 0 {
				t.Fatalf("token generation = %d, want 0", got)
			}
		})
	}
}

func TestVaultClient_StaticTokenModeDoesNotCreateKubernetesAuthenticator(t *testing.T) {
	vaultClient := newVaultTestClient(t, http.StatusForbidden, `{"errors":["permission denied"]}`)
	vaultClient.client.SetToken("static-token")

	_, err := vaultClient.FetchSecret(t.Context(), "team/app", nil)
	if !errors.Is(err, domain.ErrSecretFetchFailed) {
		t.Fatalf("FetchSecret() error = %v, want secret fetch failure", err)
	}
	if vaultClient.k8sAuthFactory != nil {
		t.Fatal("static token client unexpectedly has a Kubernetes auth factory")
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
