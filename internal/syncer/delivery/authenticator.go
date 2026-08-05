package delivery

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
)

var (
	errAuthenticationFailed = errors.New("caller authentication failed")
	errSecretAccessDisabled = errors.New("webhook secret access is disabled")
)

// CallerIdentity 是已驗證的 Webhook 呼叫端身分。
type CallerIdentity struct {
	Method    string
	Principal string
}

// RequestAuthenticator 驗證 HTTP request 的呼叫來源。
type RequestAuthenticator interface {
	Authenticate(r *http.Request) (CallerIdentity, error)
}

// BearerAuthenticator 使用啟動時載入的 bearer token 驗證請求。
type BearerAuthenticator struct{ token []byte }

// NewBearerAuthenticator 從唯讀檔案載入 bearer token。
func NewBearerAuthenticator(path string) (*BearerAuthenticator, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read webhook bearer token: %w", err)
	}
	token := []byte(strings.TrimSpace(string(raw)))
	if len(token) == 0 {
		return nil, fmt.Errorf("webhook bearer token must not be empty")
	}
	return &BearerAuthenticator{token: token}, nil
}

// Authenticate 使用 constant-time comparison 比對 bearer token。
func (a *BearerAuthenticator) Authenticate(r *http.Request) (CallerIdentity, error) {
	const prefix = "Bearer "
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, prefix) {
		return CallerIdentity{}, errAuthenticationFailed
	}
	got := []byte(strings.TrimSpace(strings.TrimPrefix(header, prefix)))
	if len(got) != len(a.token) || subtle.ConstantTimeCompare(got, a.token) != 1 {
		return CallerIdentity{}, errAuthenticationFailed
	}
	return CallerIdentity{Method: "bearer", Principal: "kube-apiserver"}, nil
}

// MTLSAuthenticator 限制已通過 TLS chain 驗證的 client principal。
type MTLSAuthenticator struct{ principals map[string]struct{} }

// NewMTLSAuthenticator 建立 principal allowlist。
func NewMTLSAuthenticator(principals []string) *MTLSAuthenticator {
	allowed := make(map[string]struct{}, len(principals))
	for _, principal := range principals {
		allowed[strings.TrimSpace(principal)] = struct{}{}
	}
	return &MTLSAuthenticator{principals: allowed}
}

// Authenticate 驗證 client certificate 已由 TLS 驗證且 principal 在 allowlist。
func (a *MTLSAuthenticator) Authenticate(r *http.Request) (CallerIdentity, error) {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) == 0 {
		return CallerIdentity{}, errAuthenticationFailed
	}
	cert := r.TLS.PeerCertificates[0]
	candidates := []string{cert.Subject.CommonName}
	for _, uri := range cert.URIs {
		candidates = append(candidates, uri.String())
	}
	for _, principal := range candidates {
		if _, ok := a.principals[principal]; ok {
			return CallerIdentity{Method: "mtls", Principal: principal}, nil
		}
	}
	return CallerIdentity{}, errAuthenticationFailed
}

// DisabledAuthenticator 明確關閉 Webhook 機密讀取，不提供匿名模式。
type DisabledAuthenticator struct{}

// Authenticate 永遠拒絕請求。
func (DisabledAuthenticator) Authenticate(*http.Request) (CallerIdentity, error) {
	return CallerIdentity{}, errSecretAccessDisabled
}

func authenticationFailureReason(err error) AdmissionSecurityReason {
	if errors.Is(err, errSecretAccessDisabled) {
		return AdmissionSecurityReasonAccessDisabled
	}
	return AdmissionSecurityReasonAuthenticationFailed
}
