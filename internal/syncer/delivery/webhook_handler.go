// Package delivery 提供 WebhookHandler 實作，用於處理 K8s Mutating Webhook 的請求解析與回應。
package delivery

import (
	"context"
	"encoding/json"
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
	mutator          Mutator
	authenticator    RequestAuthenticator
	securityRecorder AdmissionSecurityRecorder
}

// NewWebhookHandler 建立 WebhookHandler。
func NewWebhookHandler(mutator Mutator, authenticator RequestAuthenticator, securityRecorder AdmissionSecurityRecorder) *WebhookHandler {
	return &WebhookHandler{mutator: mutator, authenticator: authenticator, securityRecorder: securityRecorder}
}

// ServeHTTP 實作 http.Handler 介面。
func (h *WebhookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.authenticator == nil {
		recordAdmissionSecurity(r.Context(), h.securityRecorder, AdmissionSecurityObservation{
			Gate: AdmissionSecurityGateCallerAuthentication, Decision: AdmissionSecurityDecisionDeny,
			Reason: AdmissionSecurityReasonNotConfigured,
		})
		http.Error(w, "caller authentication is not configured", http.StatusServiceUnavailable)
		return
	}
	if _, err := h.authenticator.Authenticate(r); err != nil {
		recordAdmissionSecurity(r.Context(), h.securityRecorder, AdmissionSecurityObservation{
			Gate: AdmissionSecurityGateCallerAuthentication, Decision: AdmissionSecurityDecisionDeny,
			Reason: authenticationFailureReason(err),
		})
		http.Error(w, "caller authentication failed", http.StatusUnauthorized)
		return
	}
	recordAdmissionSecurity(r.Context(), h.securityRecorder, AdmissionSecurityObservation{
		Gate: AdmissionSecurityGateCallerAuthentication, Decision: AdmissionSecurityDecisionAllow,
		Reason: AdmissionSecurityReasonAuthenticated,
	})

	requestID := uuid.NewString()
	w.Header().Set("X-Request-ID", requestID)
	ctx := zlogger.WithRequestID(r.Context(), requestID)
	ctx = zlogger.WithComponent(ctx, "webhook")
	ctx = zlogger.WithOperation(ctx, "mutate")

	// 限制 request body 大小，防止記憶體耗盡
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)

	var review admissionv1.AdmissionReview
	if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
		recordAdmissionSecurity(ctx, h.securityRecorder, AdmissionSecurityObservation{
			Gate: AdmissionSecurityGateAdmissionContract, Decision: AdmissionSecurityDecisionDeny,
			Reason: AdmissionSecurityReasonDecodeFailed,
		})
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if err := validateAdmissionReview(&review); err != nil {
		recordAdmissionSecurity(ctx, h.securityRecorder, AdmissionSecurityObservation{
			Gate: AdmissionSecurityGateAdmissionContract, Decision: AdmissionSecurityDecisionDeny,
			Reason: admissionContractFailureReason(err),
		})
		http.Error(w, "invalid AdmissionReview", http.StatusBadRequest)
		return
	}
	recordAdmissionSecurity(ctx, h.securityRecorder, AdmissionSecurityObservation{
		Gate: AdmissionSecurityGateAdmissionContract, Decision: AdmissionSecurityDecisionAllow,
		Reason: AdmissionSecurityReasonValid,
	})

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

type admissionContractError struct {
	reason  AdmissionSecurityReason
	message string
}

func (e *admissionContractError) Error() string {
	return e.message
}

func newAdmissionContractError(reason AdmissionSecurityReason, message string) error {
	return &admissionContractError{reason: reason, message: message}
}

func admissionContractFailureReason(err error) AdmissionSecurityReason {
	if contractErr, ok := err.(*admissionContractError); ok {
		return contractErr.reason
	}
	return AdmissionSecurityReasonInvalidObject
}

func validateAdmissionReview(review *admissionv1.AdmissionReview) error {
	if review.APIVersion != "admission.k8s.io/v1" || review.Kind != "AdmissionReview" {
		return newAdmissionContractError(AdmissionSecurityReasonInvalidTypeMeta, "invalid apiVersion or kind")
	}
	req := review.Request
	if req == nil || req.UID == "" || len(req.Object.Raw) == 0 {
		return newAdmissionContractError(AdmissionSecurityReasonMissingRequestFields, "request, uid, and object must not be empty")
	}
	if req.Resource.Group != "" || req.Resource.Version != "v1" || req.Resource.Resource != "pods" {
		return newAdmissionContractError(AdmissionSecurityReasonInvalidResource, "resource must be core/v1 pods")
	}
	if req.Kind.Group != "" || req.Kind.Version != "v1" || req.Kind.Kind != "Pod" {
		return newAdmissionContractError(AdmissionSecurityReasonInvalidKind, "kind must be core/v1 Pod")
	}
	if req.Operation != admissionv1.Create {
		return newAdmissionContractError(AdmissionSecurityReasonInvalidOperation, "operation must be CREATE")
	}
	if req.Namespace == "" {
		return newAdmissionContractError(AdmissionSecurityReasonMissingNamespace, "namespace must not be empty")
	}
	var pod corev1.Pod
	if err := json.Unmarshal(req.Object.Raw, &pod); err != nil {
		return newAdmissionContractError(AdmissionSecurityReasonInvalidObject, "invalid pod object")
	}
	if pod.Namespace != "" && pod.Namespace != req.Namespace {
		return newAdmissionContractError(AdmissionSecurityReasonNamespaceMismatch, "request namespace does not match Pod namespace")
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
