package delivery

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http/httptest"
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
