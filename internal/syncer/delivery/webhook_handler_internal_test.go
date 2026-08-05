package delivery

import (
	"errors"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
)

func TestSafeMutateErrorFields_RedactsRawError(t *testing.T) {
	marker := "customer/production/database"
	fields := safeMutateErrorFields(errors.New(marker))
	if len(fields) != 1 || fields[0].Key != "error.category" || fields[0].String != "operation_failed" {
		t.Fatalf("safe mutate error fields = %+v, want one fixed category", fields)
	}
}

func validAdmissionReviewForContractTest() *admissionv1.AdmissionReview {
	return &admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{APIVersion: "admission.k8s.io/v1", Kind: "AdmissionReview"},
		Request: &admissionv1.AdmissionRequest{
			UID:       types.UID("test-uid"),
			Namespace: "team-a",
			Kind:      metav1.GroupVersionKind{Version: "v1", Kind: "Pod"},
			Resource:  metav1.GroupVersionResource{Version: "v1", Resource: "pods"},
			Operation: admissionv1.Create,
			Object: runtime.RawExtension{
				Raw: []byte(`{"apiVersion":"v1","kind":"Pod","metadata":{"namespace":"team-a"}}`),
			},
		},
	}
}

func TestAdmissionContractReasonTaxonomy(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*admissionv1.AdmissionReview)
		want   AdmissionSecurityReason
	}{
		{name: "invalid type meta", mutate: func(review *admissionv1.AdmissionReview) {
			review.APIVersion = "v1"
		}, want: AdmissionSecurityReasonInvalidTypeMeta},
		{name: "missing request fields", mutate: func(review *admissionv1.AdmissionReview) {
			review.Request.UID = ""
		}, want: AdmissionSecurityReasonMissingRequestFields},
		{name: "invalid resource", mutate: func(review *admissionv1.AdmissionReview) {
			review.Request.Resource.Resource = "secrets"
		}, want: AdmissionSecurityReasonInvalidResource},
		{name: "invalid kind", mutate: func(review *admissionv1.AdmissionReview) {
			review.Request.Kind.Kind = "Secret"
		}, want: AdmissionSecurityReasonInvalidKind},
		{name: "invalid operation", mutate: func(review *admissionv1.AdmissionReview) {
			review.Request.Operation = admissionv1.Update
		}, want: AdmissionSecurityReasonInvalidOperation},
		{name: "missing namespace", mutate: func(review *admissionv1.AdmissionReview) {
			review.Request.Namespace = ""
		}, want: AdmissionSecurityReasonMissingNamespace},
		{name: "invalid object", mutate: func(review *admissionv1.AdmissionReview) {
			review.Request.Object.Raw = []byte(`{"metadata":`)
		}, want: AdmissionSecurityReasonInvalidObject},
		{name: "namespace mismatch", mutate: func(review *admissionv1.AdmissionReview) {
			review.Request.Namespace = "team-b"
		}, want: AdmissionSecurityReasonNamespaceMismatch},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			review := validAdmissionReviewForContractTest()
			tt.mutate(review)
			err := validateAdmissionReview(review)
			if err == nil {
				t.Fatal("validateAdmissionReview() error = nil, want error")
			}
			if got := admissionContractFailureReason(err); got != tt.want {
				t.Fatalf("admission contract reason = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAuthenticationFailureReason(t *testing.T) {
	if got := authenticationFailureReason(errSecretAccessDisabled); got != AdmissionSecurityReasonAccessDisabled {
		t.Fatalf("disabled authentication reason = %q, want access_disabled", got)
	}
	if got := authenticationFailureReason(errors.New("credential marker")); got != AdmissionSecurityReasonAuthenticationFailed {
		t.Fatalf("generic authentication reason = %q, want authentication_failed", got)
	}
}

func TestValidateAdmissionReview_InvalidObjectRedactsBody(t *testing.T) {
	marker := "sensitive-admission-body-marker"
	review := validAdmissionReviewForContractTest()
	review.Request.Object.Raw = []byte(marker)
	err := validateAdmissionReview(review)
	if err == nil || admissionContractFailureReason(err) != AdmissionSecurityReasonInvalidObject {
		t.Fatalf("validateAdmissionReview() error = %v, want invalid object", err)
	}
	if strings.Contains(err.Error(), marker) {
		t.Fatalf("validation error exposes request body marker: %v", err)
	}
}
