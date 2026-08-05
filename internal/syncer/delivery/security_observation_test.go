package delivery

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/vincent119/zlogger"
)

func TestSecurityRecorder_DenyUsesFixedFields(t *testing.T) {
	recorder := NewAdmissionSecurityRecorder().(*prometheusAdmissionSecurityRecorder)
	var message string
	var fields []zlogger.Field
	recorder.log = func(_ context.Context, gotMessage string, gotFields ...zlogger.Field) {
		message = gotMessage
		fields = append(fields, gotFields...)
	}
	recorder.Record(context.Background(), AdmissionSecurityObservation{
		Gate:     AdmissionSecurityGateCallerAuthentication,
		Decision: AdmissionSecurityDecisionDeny,
		Reason:   AdmissionSecurityReasonAuthenticationFailed,
	})
	if message != "admission security gate rejected request" {
		t.Fatalf("security log message = %q", message)
	}
	keys := make([]string, 0, len(fields))
	for _, field := range fields {
		keys = append(keys, field.Key)
	}
	if !slices.Equal(keys, []string{"gate", "decision", "reason"}) {
		t.Fatalf("security log fields = %v, want fixed gate, decision, reason", keys)
	}
}

func TestSecurityRecorder_AllowDoesNotLog(t *testing.T) {
	recorder := NewAdmissionSecurityRecorder().(*prometheusAdmissionSecurityRecorder)
	logCalls := 0
	recorder.log = func(context.Context, string, ...zlogger.Field) { logCalls++ }
	recorder.Record(context.Background(), AdmissionSecurityObservation{
		Gate:     AdmissionSecurityGateAdmissionContract,
		Decision: AdmissionSecurityDecisionAllow,
		Reason:   AdmissionSecurityReasonValid,
	})
	if logCalls != 0 {
		t.Fatalf("allow security log calls = %d, want 0", logCalls)
	}
}

func TestSecurityRecorder_InvalidTupleIsIgnored(t *testing.T) {
	recorder := NewAdmissionSecurityRecorder().(*prometheusAdmissionSecurityRecorder)
	logCalls := 0
	recorder.log = func(context.Context, string, ...zlogger.Field) { logCalls++ }
	recorder.Record(context.Background(), AdmissionSecurityObservation{
		Gate:     AdmissionSecurityGateCallerAuthentication,
		Decision: AdmissionSecurityDecisionAllow,
		Reason:   AdmissionSecurityReasonValid,
	})
	if logCalls != 0 {
		t.Fatalf("invalid tuple security log calls = %d, want 0", logCalls)
	}
	if validAdmissionSecurityObservation(AdmissionSecurityObservation{
		Gate: AdmissionSecurityGateCallerAuthentication, Decision: AdmissionSecurityDecisionAllow,
		Reason: AdmissionSecurityReasonValid,
	}) {
		t.Fatal("invalid admission security tuple must be rejected")
	}
}

func TestSecurityRejectLogFields_RedactSensitiveMarkers(t *testing.T) {
	marker := "sensitive-token-principal-uid-path"
	recorder := NewAdmissionSecurityRecorder().(*prometheusAdmissionSecurityRecorder)
	var fields []zlogger.Field
	recorder.log = func(_ context.Context, _ string, gotFields ...zlogger.Field) {
		fields = append(fields, gotFields...)
	}
	recorder.Record(context.Background(), AdmissionSecurityObservation{
		Gate: AdmissionSecurityGateCallerAuthentication, Decision: AdmissionSecurityDecisionDeny,
		Reason: authenticationFailureReason(errors.New(marker)),
	})
	for _, field := range fields {
		if strings.Contains(field.Key, marker) || strings.Contains(field.String, marker) {
			t.Fatalf("security log field exposes sensitive marker: %+v", field)
		}
	}
}

func TestValidAdmissionContractDenyReason(t *testing.T) {
	validReasons := []AdmissionSecurityReason{
		AdmissionSecurityReasonDecodeFailed,
		AdmissionSecurityReasonInvalidTypeMeta,
		AdmissionSecurityReasonMissingRequestFields,
		AdmissionSecurityReasonInvalidResource,
		AdmissionSecurityReasonInvalidKind,
		AdmissionSecurityReasonInvalidOperation,
		AdmissionSecurityReasonMissingNamespace,
		AdmissionSecurityReasonInvalidObject,
		AdmissionSecurityReasonNamespaceMismatch,
	}
	for _, reason := range validReasons {
		if !validAdmissionContractDenyReason(reason) {
			t.Fatalf("validAdmissionContractDenyReason(%q) = false, want true", reason)
		}
		observation := AdmissionSecurityObservation{
			Gate:     AdmissionSecurityGateAdmissionContract,
			Decision: AdmissionSecurityDecisionDeny,
			Reason:   reason,
		}
		if !validAdmissionSecurityObservation(observation) {
			t.Fatalf("validAdmissionSecurityObservation(%+v) = false, want true", observation)
		}
	}

	if validAdmissionContractDenyReason(AdmissionSecurityReason("unknown")) {
		t.Fatal("unknown admission contract deny reason must be rejected")
	}
}

func TestSecurityRecorder_NilRecorderIsSafe(t *testing.T) {
	var recorder *prometheusAdmissionSecurityRecorder
	recorder.Record(context.Background(), AdmissionSecurityObservation{})
	recordAdmissionSecurity(context.Background(), nil, AdmissionSecurityObservation{})
}
