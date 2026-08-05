package infra

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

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
