package delivery

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestMTLSAuthenticator_PrincipalAllowlist(t *testing.T) {
	certificate := &x509.Certificate{}
	certificate.Subject.CommonName = "kube-apiserver"
	request := httptest.NewRequest("POST", "/mutate", nil)
	request.TLS = &tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{certificate},
		VerifiedChains:   [][]*x509.Certificate{{certificate}},
	}

	authenticator := NewMTLSAuthenticator([]string{"kube-apiserver"})
	identity, err := authenticator.Authenticate(request)
	if err != nil {
		t.Fatalf("Authenticate() error = %v", err)
	}
	if identity.Method != "mtls" || identity.Principal != "kube-apiserver" {
		t.Fatalf("caller identity = %+v, want allowed mTLS principal", identity)
	}

	authenticator = NewMTLSAuthenticator([]string{"different-principal"})
	if _, err := authenticator.Authenticate(request); !errors.Is(err, errAuthenticationFailed) {
		t.Fatalf("Authenticate() error = %v, want authentication failure", err)
	}
}

func TestDisabledAuthenticator_ReturnsAccessDisabledSentinel(t *testing.T) {
	_, err := (DisabledAuthenticator{}).Authenticate(httptest.NewRequest("POST", "/mutate", nil))
	if !errors.Is(err, errSecretAccessDisabled) {
		t.Fatalf("Authenticate() error = %v, want access disabled", err)
	}
}

func TestNewBearerAuthenticator(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		if authenticator, err := NewBearerAuthenticator(filepath.Join(t.TempDir(), "missing")); err == nil || authenticator != nil {
			t.Fatalf("NewBearerAuthenticator() = (%T, %v), want nil and error", authenticator, err)
		}
	})

	t.Run("empty token", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(path, []byte(" \n"), 0o600); err != nil {
			t.Fatalf("write token file: %v", err)
		}
		if authenticator, err := NewBearerAuthenticator(path); err == nil || authenticator != nil {
			t.Fatalf("NewBearerAuthenticator() = (%T, %v), want nil and error", authenticator, err)
		}
	})

	t.Run("valid token", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(path, []byte("test-token\n"), 0o600); err != nil {
			t.Fatalf("write token file: %v", err)
		}
		authenticator, err := NewBearerAuthenticator(path)
		if err != nil {
			t.Fatalf("NewBearerAuthenticator() error = %v", err)
		}
		tests := []struct {
			name    string
			header  string
			wantErr bool
		}{
			{name: "missing header", wantErr: true},
			{name: "wrong token length", header: "Bearer short", wantErr: true},
			{name: "wrong token", header: "Bearer test-taken", wantErr: true},
			{name: "valid token", header: "Bearer test-token"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				request := httptest.NewRequest("POST", "/mutate", nil)
				request.Header.Set("Authorization", tt.header)
				identity, authenticateErr := authenticator.Authenticate(request)
				if (authenticateErr != nil) != tt.wantErr {
					t.Fatalf("Authenticate() error = %v, wantErr %v", authenticateErr, tt.wantErr)
				}
				if !tt.wantErr && (identity.Method != "bearer" || identity.Principal != "kube-apiserver") {
					t.Fatalf("caller identity = %+v, want bearer kube-apiserver", identity)
				}
			})
		}
	})
}

func TestMTLSAuthenticator_RequiresVerifiedCertificate(t *testing.T) {
	authenticator := NewMTLSAuthenticator([]string{"spiffe://cluster.local/ns/team-a/sa/app"})
	request := httptest.NewRequest("POST", "/mutate", nil)
	if _, err := authenticator.Authenticate(request); !errors.Is(err, errAuthenticationFailed) {
		t.Fatalf("Authenticate() error = %v, want authentication failure", err)
	}

	principal, err := url.Parse("spiffe://cluster.local/ns/team-a/sa/app")
	if err != nil {
		t.Fatalf("parse SPIFFE principal: %v", err)
	}
	certificate := &x509.Certificate{URIs: []*url.URL{principal}}
	request.TLS = &tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{certificate},
		VerifiedChains:   [][]*x509.Certificate{{certificate}},
	}
	identity, err := authenticator.Authenticate(request)
	if err != nil {
		t.Fatalf("Authenticate() error = %v", err)
	}
	if identity.Principal != principal.String() {
		t.Fatalf("caller principal = %q, want %q", identity.Principal, principal.String())
	}
}
