package delivery

import (
	"context"

	"github.com/vincent119/zlogger"

	"vault-agent/internal/infra/metrics"
)

// AdmissionSecurityGate 表示Webhook delivery的固定安全閘門。
type AdmissionSecurityGate string

// AdmissionSecurityDecision 表示安全閘門的固定結果。
type AdmissionSecurityDecision string

// AdmissionSecurityReason 表示安全閘門的固定原因分類。
type AdmissionSecurityReason string

const (
	AdmissionSecurityGateCallerAuthentication AdmissionSecurityGate = "caller_authentication"
	AdmissionSecurityGateAdmissionContract    AdmissionSecurityGate = "admission_contract"

	AdmissionSecurityDecisionAllow AdmissionSecurityDecision = "allow"
	AdmissionSecurityDecisionDeny  AdmissionSecurityDecision = "deny"

	AdmissionSecurityReasonAuthenticated        AdmissionSecurityReason = "authenticated"
	AdmissionSecurityReasonAuthenticationFailed AdmissionSecurityReason = "authentication_failed"
	AdmissionSecurityReasonNotConfigured        AdmissionSecurityReason = "not_configured"
	AdmissionSecurityReasonAccessDisabled       AdmissionSecurityReason = "access_disabled"
	AdmissionSecurityReasonValid                AdmissionSecurityReason = "valid"
	AdmissionSecurityReasonDecodeFailed         AdmissionSecurityReason = "decode_failed"
	AdmissionSecurityReasonInvalidTypeMeta      AdmissionSecurityReason = "invalid_type_meta"
	AdmissionSecurityReasonMissingRequestFields AdmissionSecurityReason = "missing_request_fields"
	AdmissionSecurityReasonInvalidResource      AdmissionSecurityReason = "invalid_resource"
	AdmissionSecurityReasonInvalidKind          AdmissionSecurityReason = "invalid_kind"
	AdmissionSecurityReasonInvalidOperation     AdmissionSecurityReason = "invalid_operation"
	AdmissionSecurityReasonMissingNamespace     AdmissionSecurityReason = "missing_namespace"
	AdmissionSecurityReasonInvalidObject        AdmissionSecurityReason = "invalid_object"
	AdmissionSecurityReasonNamespaceMismatch    AdmissionSecurityReason = "namespace_mismatch"
)

// AdmissionSecurityObservation 不包含caller identity或AdmissionReview metadata。
type AdmissionSecurityObservation struct {
	Gate     AdmissionSecurityGate
	Decision AdmissionSecurityDecision
	Reason   AdmissionSecurityReason
}

// AdmissionSecurityRecorder 記錄安全閘門結果，不得改變control flow。
type AdmissionSecurityRecorder interface {
	Record(context.Context, AdmissionSecurityObservation)
}

type admissionSecurityLogFunc func(context.Context, string, ...zlogger.Field)

type prometheusAdmissionSecurityRecorder struct {
	log admissionSecurityLogFunc
}

// NewAdmissionSecurityRecorder 建立production metric與安全拒絕日誌recorder。
func NewAdmissionSecurityRecorder() AdmissionSecurityRecorder {
	return &prometheusAdmissionSecurityRecorder{log: zlogger.WarnContext}
}

func (r *prometheusAdmissionSecurityRecorder) Record(ctx context.Context, observation AdmissionSecurityObservation) {
	if r == nil || !validAdmissionSecurityObservation(observation) {
		return
	}
	metrics.AdmissionSecurityDecisionsTotal.WithLabelValues(
		string(observation.Gate),
		string(observation.Decision),
		string(observation.Reason),
	).Inc()
	if observation.Decision != AdmissionSecurityDecisionDeny || r.log == nil {
		return
	}
	r.log(ctx, "admission security gate rejected request",
		zlogger.String("gate", string(observation.Gate)),
		zlogger.String("decision", string(observation.Decision)),
		zlogger.String("reason", string(observation.Reason)),
	)
}

func validAdmissionSecurityObservation(observation AdmissionSecurityObservation) bool {
	switch {
	case observation.Gate == AdmissionSecurityGateCallerAuthentication &&
		observation.Decision == AdmissionSecurityDecisionAllow &&
		observation.Reason == AdmissionSecurityReasonAuthenticated:
		return true
	case observation.Gate == AdmissionSecurityGateCallerAuthentication &&
		observation.Decision == AdmissionSecurityDecisionDeny &&
		(observation.Reason == AdmissionSecurityReasonAuthenticationFailed ||
			observation.Reason == AdmissionSecurityReasonNotConfigured ||
			observation.Reason == AdmissionSecurityReasonAccessDisabled):
		return true
	case observation.Gate == AdmissionSecurityGateAdmissionContract &&
		observation.Decision == AdmissionSecurityDecisionAllow &&
		observation.Reason == AdmissionSecurityReasonValid:
		return true
	case observation.Gate == AdmissionSecurityGateAdmissionContract &&
		observation.Decision == AdmissionSecurityDecisionDeny &&
		validAdmissionContractDenyReason(observation.Reason):
		return true
	default:
		return false
	}
}

func validAdmissionContractDenyReason(reason AdmissionSecurityReason) bool {
	switch reason {
	case AdmissionSecurityReasonDecodeFailed,
		AdmissionSecurityReasonInvalidTypeMeta,
		AdmissionSecurityReasonMissingRequestFields,
		AdmissionSecurityReasonInvalidResource,
		AdmissionSecurityReasonInvalidKind,
		AdmissionSecurityReasonInvalidOperation,
		AdmissionSecurityReasonMissingNamespace,
		AdmissionSecurityReasonInvalidObject,
		AdmissionSecurityReasonNamespaceMismatch:
		return true
	default:
		return false
	}
}

func recordAdmissionSecurity(ctx context.Context, recorder AdmissionSecurityRecorder, observation AdmissionSecurityObservation) {
	if recorder != nil {
		recorder.Record(ctx, observation)
	}
}
