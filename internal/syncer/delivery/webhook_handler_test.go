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
	"slices"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"vault-agent/internal/syncer/delivery"
)

// mockMutator 是 delivery.Mutator 的測試替身。
type mockMutator struct {
	patch  []byte
	err    error
	calls  int
	events *[]string
}

func (m *mockMutator) Execute(_ context.Context, _ *admissionv1.AdmissionRequest) ([]byte, error) {
	m.calls++
	if m.events != nil {
		*m.events = append(*m.events, "mutate")
	}
	return m.patch, m.err
}

type recordingSecurityRecorder struct {
	observations []delivery.AdmissionSecurityObservation
	events       *[]string
}

func (r *recordingSecurityRecorder) Record(_ context.Context, observation delivery.AdmissionSecurityObservation) {
	r.observations = append(r.observations, observation)
	if r.events != nil {
		*r.events = append(*r.events, string(observation.Gate)+"/"+string(observation.Decision)+"/"+string(observation.Reason))
	}
}

type allowAuthenticator struct{}

func (allowAuthenticator) Authenticate(*http.Request) (delivery.CallerIdentity, error) {
	return delivery.CallerIdentity{Method: "test", Principal: "test"}, nil
}

type denyAuthenticator struct{}

func (denyAuthenticator) Authenticate(*http.Request) (delivery.CallerIdentity, error) {
	return delivery.CallerIdentity{}, errors.New("denied")
}

type trackingReader struct {
	reads int
}

func (r *trackingReader) Read([]byte) (int, error) {
	r.reads++
	return 0, errors.New("body must not be read")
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
	return delivery.NewWebhookHandler(m, allowAuthenticator{}, &recordingSecurityRecorder{})
}

func TestWebhookHandler_MethodNotAllowed(t *testing.T) {
	t.Parallel()
	recorder := &recordingSecurityRecorder{}
	h := delivery.NewWebhookHandler(&mockMutator{}, allowAuthenticator{}, recorder)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/mutate", nil)
	h.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want %d", w.Code, http.StatusMethodNotAllowed)
	}
	if w.Body.String() != "method not allowed\n" {
		t.Fatalf("response body = %q, want method not allowed", w.Body.String())
	}
	if len(recorder.observations) != 0 {
		t.Fatalf("security observations = %+v, want none for non-POST request", recorder.observations)
	}
}

func TestWebhookHandler_SecurityObservationOrder(t *testing.T) {
	events := []string{}
	recorder := &recordingSecurityRecorder{events: &events}
	mutator := &mockMutator{patch: []byte("[]"), events: &events}
	h := delivery.NewWebhookHandler(mutator, allowAuthenticator{}, recorder)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mutate", bytes.NewBuffer(makeReviewBody("uid-order")))

	h.ServeHTTP(w, r)

	want := []string{
		"caller_authentication/allow/authenticated",
		"admission_contract/allow/valid",
		"mutate",
	}
	if !slices.Equal(events, want) {
		t.Fatalf("security event order = %v, want %v", events, want)
	}
}

func TestWebhookHandler_AuthenticationControlStateObservation(t *testing.T) {
	tests := []struct {
		name          string
		authenticator delivery.RequestAuthenticator
		wantStatus    int
		wantReason    delivery.AdmissionSecurityReason
		wantBody      string
	}{
		{name: "not configured", authenticator: nil, wantStatus: http.StatusServiceUnavailable, wantReason: delivery.AdmissionSecurityReasonNotConfigured, wantBody: "caller authentication is not configured\n"},
		{name: "access disabled", authenticator: delivery.DisabledAuthenticator{}, wantStatus: http.StatusUnauthorized, wantReason: delivery.AdmissionSecurityReasonAccessDisabled, wantBody: "caller authentication failed\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := &recordingSecurityRecorder{}
			mutator := &mockMutator{}
			body := &trackingReader{}
			h := delivery.NewWebhookHandler(mutator, tt.authenticator, recorder)
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/mutate", body)

			h.ServeHTTP(w, r)

			if w.Code != tt.wantStatus || mutator.calls != 0 || body.reads != 0 {
				t.Fatalf("status/mutator/body reads = %d/%d/%d, want %d/0/0", w.Code, mutator.calls, body.reads, tt.wantStatus)
			}
			if w.Body.String() != tt.wantBody {
				t.Fatalf("response body = %q, want %q", w.Body.String(), tt.wantBody)
			}
			if len(recorder.observations) != 1 || recorder.observations[0].Reason != tt.wantReason {
				t.Fatalf("security observations = %+v, want one %q denial", recorder.observations, tt.wantReason)
			}
		})
	}
}

func TestWebhookHandler_AdmissionDecodeObservation(t *testing.T) {
	recorder := &recordingSecurityRecorder{}
	mutator := &mockMutator{}
	h := delivery.NewWebhookHandler(mutator, allowAuthenticator{}, recorder)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mutate", bytes.NewBufferString("sensitive-body-marker"))

	h.ServeHTTP(w, r)

	if w.Code != http.StatusBadRequest || mutator.calls != 0 {
		t.Fatalf("status/mutator calls = %d/%d, want 400/0", w.Code, mutator.calls)
	}
	if w.Body.String() != "bad request\n" {
		t.Fatalf("response body = %q, want bad request", w.Body.String())
	}
	if len(recorder.observations) != 2 || recorder.observations[1].Reason != delivery.AdmissionSecurityReasonDecodeFailed {
		t.Fatalf("security observations = %+v, want auth allow then decode failure", recorder.observations)
	}
}

func TestWebhookHandler_NilSecurityRecorderDoesNotChangeResponse(t *testing.T) {
	mutator := &mockMutator{patch: []byte("[]")}
	h := delivery.NewWebhookHandler(mutator, allowAuthenticator{}, nil)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mutate", bytes.NewBuffer(makeReviewBody("uid-nil-recorder")))

	h.ServeHTTP(w, r)

	if w.Code != http.StatusOK || mutator.calls != 1 {
		t.Fatalf("status/mutator calls = %d/%d, want 200/1", w.Code, mutator.calls)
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

func TestWebhookHandler_AuthenticationDeniedObservation(t *testing.T) {
	m := &mockMutator{}
	recorder := &recordingSecurityRecorder{}
	h := delivery.NewWebhookHandler(m, denyAuthenticator{}, recorder)
	w := httptest.NewRecorder()
	body := &trackingReader{}
	r := httptest.NewRequest(http.MethodPost, "/mutate", body)
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized || m.calls != 0 || body.reads != 0 {
		t.Fatalf("status/mutator/body reads = %d/%d/%d, want 401/0/0", w.Code, m.calls, body.reads)
	}
	if w.Body.String() != "caller authentication failed\n" {
		t.Fatalf("response body = %q, want caller authentication failed", w.Body.String())
	}
	if len(recorder.observations) != 1 || recorder.observations[0].Reason != delivery.AdmissionSecurityReasonAuthenticationFailed {
		t.Fatalf("security observations = %+v, want one authentication failure", recorder.observations)
	}
}

func TestWebhookHandler_InvalidAdmissionReviewDoesNotFetch(t *testing.T) {
	m := &mockMutator{}
	recorder := &recordingSecurityRecorder{}
	h := delivery.NewWebhookHandler(m, allowAuthenticator{}, recorder)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mutate", bytes.NewBufferString(`{"apiVersion":"admission.k8s.io/v1","kind":"AdmissionReview"}`))
	h.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest || m.calls != 0 {
		t.Fatalf("status=%d calls=%d, want contract error without mutator call", w.Code, m.calls)
	}
	if w.Body.String() != "invalid AdmissionReview\n" {
		t.Fatalf("response body = %q, want invalid AdmissionReview", w.Body.String())
	}
	if len(recorder.observations) != 2 || recorder.observations[1].Reason != delivery.AdmissionSecurityReasonMissingRequestFields {
		t.Fatalf("security observations = %+v, want auth allow then missing request fields", recorder.observations)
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
	if resp.Response.Result == nil || resp.Response.Result.Message != "secret injection failed" {
		t.Fatalf("result = %+v, want generic secret injection failure", resp.Response.Result)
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
