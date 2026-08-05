package infra

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	vault "github.com/hashicorp/vault/api"
)

func TestVaultKubernetesAuthFactory_ReadsLatestServiceAccountToken(t *testing.T) {
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("test-token-a"), 0o600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}

	var tokens []string
	config := vault.DefaultConfig()
	config.Address = "http://vault.test"
	config.MaxRetries = 0
	config.HttpClient.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatalf("io.ReadAll() error = %v", err)
		}
		var payload struct {
			JWT string `json:"jwt"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatalf("json.Unmarshal() error = %v", err)
		}
		tokens = append(tokens, payload.JWT)
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     http.StatusText(http.StatusOK),
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"auth":{"client_token":"vault-token"}}`)),
			Request:    request,
		}, nil
	})
	client, err := vault.NewClient(config)
	if err != nil {
		t.Fatalf("vault.NewClient() error = %v", err)
	}

	factory := newFileVaultKubernetesAuthFactory("test-role", "test-auth", tokenPath)
	first, err := factory.New(t.Context())
	if err != nil {
		t.Fatalf("factory.New() first error = %v", err)
	}
	if _, err := first.Login(t.Context(), client); err != nil {
		t.Fatalf("Login() first error = %v", err)
	}

	if err := os.WriteFile(tokenPath, []byte("test-token-b"), 0o600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}
	second, err := factory.New(t.Context())
	if err != nil {
		t.Fatalf("factory.New() second error = %v", err)
	}
	if _, err := second.Login(t.Context(), client); err != nil {
		t.Fatalf("Login() second error = %v", err)
	}

	want := []string{"test-token-a", "test-token-b"}
	if len(tokens) != len(want) {
		t.Fatalf("login token count = %d, want %d", len(tokens), len(want))
	}
	for i := range want {
		if tokens[i] != want[i] {
			t.Fatalf("login token[%d] = %q, want %q", i, tokens[i], want[i])
		}
	}
}

func TestVaultKubernetesAuthFactory_CanceledContextStopsConstruction(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	factory := newFileVaultKubernetesAuthFactory("test-role", "test-auth", filepath.Join(t.TempDir(), "missing-token"))

	_, err := factory.New(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("factory.New() error = %v, want context canceled", err)
	}
}

func TestVaultKubernetesAuthFactory_ReadFailureRedactsTokenPath(t *testing.T) {
	marker := "sensitive-token-path-marker"
	factory := newFileVaultKubernetesAuthFactory("test-role", "test-auth", filepath.Join(t.TempDir(), marker))

	_, err := factory.New(t.Context())
	if err == nil {
		t.Fatal("factory.New() error = nil, want failure")
	}
	if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), "test-role") || strings.Contains(err.Error(), "test-auth") {
		t.Fatalf("factory.New() error exposes sensitive authentication metadata: %v", err)
	}
}
