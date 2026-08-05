// Package delivery 提供 WebhookHandler 實作，用於處理 K8s Mutating Webhook 的請求解析與回應。
package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/vincent119/zlogger"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"vault-agent/internal/infra/metrics"
	"vault-agent/internal/syncer/application"
)

const maxRequestBodyBytes = 1 << 20 // 1 MiB，防止惡意大 payload

// Mutator 定義 Webhook 所需的 mutation 行為介面，方便測試時替換 mock。
type Mutator interface {
	Execute(ctx context.Context, req *admissionv1.AdmissionRequest) ([]byte, error)
}

// WebhookHandler 實作 /mutate HTTP endpoint 的請求解析與回應。
type WebhookHandler struct {
	mutator       Mutator
	authenticator RequestAuthenticator
}

// NewWebhookHandler 建立 WebhookHandler。
func NewWebhookHandler(mutator Mutator, authenticator RequestAuthenticator) *WebhookHandler {
	return &WebhookHandler{mutator: mutator, authenticator: authenticator}
}

// ServeHTTP 實作 http.Handler 介面。
func (h *WebhookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.authenticator == nil {
		http.Error(w, "caller authentication is not configured", http.StatusServiceUnavailable)
		return
	}
	if _, err := h.authenticator.Authenticate(r); err != nil {
		http.Error(w, "caller authentication failed", http.StatusUnauthorized)
		return
	}

	requestID := uuid.NewString()
	w.Header().Set("X-Request-ID", requestID)
	ctx := zlogger.WithRequestID(r.Context(), requestID)
	ctx = zlogger.WithComponent(ctx, "webhook")
	ctx = zlogger.WithOperation(ctx, "mutate")

	// 限制 request body 大小，防止記憶體耗盡
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)

	var review admissionv1.AdmissionReview
	if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
		zlogger.WarnContext(ctx, "decode AdmissionReview failed", zlogger.Err(err))
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if err := validateAdmissionReview(&review); err != nil {
		zlogger.WarnContext(ctx, "AdmissionReview contract validation failed", zlogger.Err(err))
		http.Error(w, "invalid AdmissionReview", http.StatusBadRequest)
		return
	}

	patch, err := h.mutator.Execute(ctx, review.Request)
	if err != nil {
		zlogger.ErrorContext(ctx, "mutate usecase failed", safeMutateErrorFields(err)...)
		metrics.MutateRequestsTotal.WithLabelValues("error").Inc()
		resp := &admissionv1.AdmissionResponse{
			UID:     review.Request.UID,
			Allowed: false,
			Result: &metav1.Status{
				Message: "secret injection failed",
			},
		}
		writeAdmissionReview(w, review.TypeMeta, resp)
		return
	}

	metrics.MutateRequestsTotal.WithLabelValues("success").Inc()
	writeAdmissionReview(w, review.TypeMeta, buildAdmissionResponse(review.Request.UID, patch))
}

func safeMutateErrorFields(err error) []zlogger.Field {
	return []zlogger.Field{zlogger.String("error.category", application.SafeErrorCategory(err))}
}

func validateAdmissionReview(review *admissionv1.AdmissionReview) error {
	if review.APIVersion != "admission.k8s.io/v1" || review.Kind != "AdmissionReview" {
		return errors.New("invalid apiVersion or kind")
	}
	req := review.Request
	if req == nil || req.UID == "" || len(req.Object.Raw) == 0 {
		return errors.New("request, uid, and object must not be empty")
	}
	if req.Resource.Group != "" || req.Resource.Version != "v1" || req.Resource.Resource != "pods" {
		return errors.New("resource must be core/v1 pods")
	}
	if req.Kind.Group != "" || req.Kind.Version != "v1" || req.Kind.Kind != "Pod" {
		return errors.New("kind must be core/v1 Pod")
	}
	if req.Operation != admissionv1.Create {
		return errors.New("operation must be CREATE")
	}
	if req.Namespace == "" {
		return errors.New("namespace must not be empty")
	}
	var pod corev1.Pod
	if err := json.Unmarshal(req.Object.Raw, &pod); err != nil {
		return fmt.Errorf("invalid pod object: %w", err)
	}
	if pod.Namespace != "" && pod.Namespace != req.Namespace {
		return errors.New("request namespace does not match Pod namespace")
	}
	return nil
}

// buildAdmissionResponse 建立帶有 JSON Patch 的 AdmissionResponse。
func buildAdmissionResponse(uid types.UID, patch []byte) *admissionv1.AdmissionResponse {
	pt := admissionv1.PatchTypeJSONPatch
	resp := &admissionv1.AdmissionResponse{
		UID:     uid,
		Allowed: true,
	}
	if len(patch) > 0 && string(patch) != "null" && string(patch) != "[]" {
		resp.Patch = patch
		resp.PatchType = &pt
	}
	return resp
}

func writeAdmissionReview(w http.ResponseWriter, typeMeta metav1.TypeMeta, resp *admissionv1.AdmissionResponse) {
	review := admissionv1.AdmissionReview{
		TypeMeta: typeMeta,
		Response: resp,
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(review)
}
