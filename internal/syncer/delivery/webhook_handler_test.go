package delivery_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"vault-agent/internal/syncer/delivery"
)

// mockMutator 是 delivery.Mutator 的測試替身。
type mockMutator struct {
	patch []byte
	err   error
	calls int
}

func (m *mockMutator) Execute(_ context.Context, _ *admissionv1.AdmissionRequest) ([]byte, error) {
	m.calls++
	return m.patch, m.err
}

type allowAuthenticator struct{}

func (allowAuthenticator) Authenticate(*http.Request) (delivery.CallerIdentity, error) {
	return delivery.CallerIdentity{Method: "test", Principal: "test"}, nil
}

type denyAuthenticator struct{}

func (denyAuthenticator) Authenticate(*http.Request) (delivery.CallerIdentity, error) {
	return delivery.CallerIdentity{}, errors.New("denied")
}

// makeReviewBody 建立含有指定 UID 的 AdmissionReview JSON。
func makeReviewBody(uid string) []byte {
	r := admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "admission.k8s.io/v1",
			Kind:       "AdmissionReview",
		},
		Request: &admissionv1.AdmissionRequest{
			UID:       types.UID(uid),
			Namespace: "default",
			Kind:      metav1.GroupVersionKind{Version: "v1", Kind: "Pod"},
			Resource:  metav1.GroupVersionResource{Version: "v1", Resource: "pods"},
			Operation: admissionv1.Create,
			Object:    runtime.RawExtension{Raw: []byte(`{"apiVersion":"v1","kind":"Pod","metadata":{"namespace":"default"}}`)},
		},
	}
	b, _ := json.Marshal(r)
	return b
}

func newHandler(m delivery.Mutator) *delivery.WebhookHandler {
	return delivery.NewWebhookHandler(m, allowAuthenticator{})
}

func TestWebhookHandler_MethodNotAllowed(t *testing.T) {
	t.Parallel()
	h := newHandler(&mockMutator{})
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/mutate", nil)
	h.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want %d", w.Code, http.StatusMethodNotAllowed)
	}
}

func TestWebhookHandler_BadRequestBody(t *testing.T) {
	t.Parallel()
	h := newHandler(&mockMutator{})
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mutate", bytes.NewBufferString("not-json"))
	h.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestWebhookHandler_UnauthenticatedRequestDoesNotFetch(t *testing.T) {
	m := &mockMutator{}
	h := delivery.NewWebhookHandler(m, denyAuthenticator{})
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mutate", bytes.NewBuffer(makeReviewBody("uid-auth")))
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized || m.calls != 0 {
		t.Fatalf("status=%d calls=%d, want unauthenticated request without mutator call", w.Code, m.calls)
	}
}

func TestWebhookHandler_InvalidAdmissionReviewDoesNotFetch(t *testing.T) {
	m := &mockMutator{}
	h := newHandler(m)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mutate", bytes.NewBufferString(`{"apiVersion":"admission.k8s.io/v1","kind":"AdmissionReview"}`))
	h.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest || m.calls != 0 {
		t.Fatalf("status=%d calls=%d, want contract error without mutator call", w.Code, m.calls)
	}
}

func TestBearerAuthenticator(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	auth, err := delivery.NewBearerAuthenticator(path)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/mutate", nil)
	r.Header.Set("Authorization", "Bearer secret-token")
	if _, err := auth.Authenticate(r); err != nil {
		t.Fatalf("valid token authentication failed: %v", err)
	}
	r.Header.Set("Authorization", "Bearer wrong-token")
	if _, err := auth.Authenticate(r); err == nil {
		t.Fatal("invalid token must not authenticate")
	}
}

func TestWebhookHandler_MutatorError_ReturnsAllowedFalse(t *testing.T) {
	t.Parallel()
	h := newHandler(&mockMutator{err: errors.New("vault down")})
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mutate", bytes.NewBuffer(makeReviewBody("uid-1")))

	h.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", w.Code)
	}
	var resp admissionv1.AdmissionReview
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.Response.Allowed {
		t.Error("expected Allowed=false on mutator error")
	}
	if resp.Response.UID != "uid-1" {
		t.Errorf("UID = %q, want uid-1", resp.Response.UID)
	}
	if resp.Response.Result == nil || resp.Response.Result.Message == "" {
		t.Error("expected non-empty error message in Result")
	}
}

func TestWebhookHandler_EmptyPatch_AllowedWithoutPatch(t *testing.T) {
	t.Parallel()
	h := newHandler(&mockMutator{patch: []byte("[]")})
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mutate", bytes.NewBuffer(makeReviewBody("uid-2")))

	h.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", w.Code)
	}
	var resp admissionv1.AdmissionReview
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if !resp.Response.Allowed {
		t.Error("expected Allowed=true for empty patch")
	}
	if resp.Response.Patch != nil {
		t.Errorf("expected nil Patch, got %s", resp.Response.Patch)
	}
	if resp.Response.PatchType != nil {
		t.Errorf("expected nil PatchType, got %v", resp.Response.PatchType)
	}
}

func TestWebhookHandler_WithPatch_PatchTypeIsJSONPatch(t *testing.T) {
	t.Parallel()
	patch := []byte(`[{"op":"add","path":"/spec/containers/0/env/-","value":{"name":"K","value":"V"}}]`)
	h := newHandler(&mockMutator{patch: patch})
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mutate", bytes.NewBuffer(makeReviewBody("uid-3")))

	h.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", w.Code)
	}
	var resp admissionv1.AdmissionReview
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if !resp.Response.Allowed {
		t.Error("expected Allowed=true")
	}
	if resp.Response.Patch == nil {
		t.Error("expected non-nil Patch")
	}
	if resp.Response.PatchType == nil || *resp.Response.PatchType != admissionv1.PatchTypeJSONPatch {
		t.Errorf("PatchType = %v, want JSONPatch", resp.Response.PatchType)
	}
}

func TestWebhookHandler_ContentType(t *testing.T) {
	t.Parallel()
	h := newHandler(&mockMutator{patch: []byte("[]")})
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mutate", bytes.NewBuffer(makeReviewBody("uid-4")))

	h.ServeHTTP(w, r)

	ct := w.Header().Get("Content-Type")
	if ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
}
