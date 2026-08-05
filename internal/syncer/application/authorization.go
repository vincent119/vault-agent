package application

import (
	"context"
	"errors"

	"github.com/vincent119/zlogger"

	"vault-agent/internal/infra/metrics"
	"vault-agent/internal/syncer/domain"
)

// AuthorizationSurface 表示授權發生的固定執行面。
type AuthorizationSurface string

// AuthorizationDecision 表示可觀測的固定授權結果。
type AuthorizationDecision string

// AuthorizationReason 表示可觀測的固定授權原因分類。
type AuthorizationReason string

const (
	AuthorizationSurfaceWebhook AuthorizationSurface = "webhook"
	AuthorizationSurfaceSync    AuthorizationSurface = "sync"

	AuthorizationDecisionAllow  AuthorizationDecision = "allow"
	AuthorizationDecisionDeny   AuthorizationDecision = "deny"
	AuthorizationDecisionBypass AuthorizationDecision = "bypass"

	AuthorizationReasonMatched        AuthorizationReason = "matched"
	AuthorizationReasonNoMatchingRule AuthorizationReason = "no_matching_rule"
	AuthorizationReasonNotInitialized AuthorizationReason = "not_initialized"
	AuthorizationReasonDisabled       AuthorizationReason = "disabled"
)

var (
	ErrAuthorizationNotInitialized = errors.New("workload authorization is not initialized")
	ErrAuthorizationDenied         = errors.New("workload is not authorized to access the requested secret")
	ErrInvalidSecretReference      = errors.New("invalid secret reference")
	ErrUnknownBackend              = errors.New("unknown secret backend")
)

// AuthorizationObservation 是不包含secret resource值的授權觀測資料。
type AuthorizationObservation struct {
	Surface        AuthorizationSurface
	Decision       AuthorizationDecision
	Reason         AuthorizationReason
	Backend        string
	Namespace      string
	ServiceAccount string
}

// AuthorizationDecisionRecorder 記錄授權結果，不得改變control flow。
type AuthorizationDecisionRecorder interface {
	Record(context.Context, AuthorizationObservation)
}

// AuthorizationAuditOptions 控制structured audit event欄位。
type AuthorizationAuditOptions struct {
	Enabled         bool
	IncludeIdentity bool
}

type authorizationAuditLogFunc func(context.Context, string, ...zlogger.Field)

type prometheusAuthorizationDecisionRecorder struct {
	auditEnabled    bool
	includeIdentity bool
	log             authorizationAuditLogFunc
}

// NewAuthorizationDecisionRecorder 建立production metric與audit recorder。
func NewAuthorizationDecisionRecorder(options AuthorizationAuditOptions) AuthorizationDecisionRecorder {
	return &prometheusAuthorizationDecisionRecorder{
		auditEnabled:    options.Enabled,
		includeIdentity: options.IncludeIdentity,
		log:             zlogger.InfoContext,
	}
}

func (r *prometheusAuthorizationDecisionRecorder) Record(ctx context.Context, observation AuthorizationObservation) {
	if r == nil || !validAuthorizationObservation(observation) {
		return
	}
	backend := normalizeAuthorizationBackend(observation.Backend)
	metrics.AuthorizationDecisionsTotal.WithLabelValues(
		string(observation.Surface),
		string(observation.Decision),
		string(observation.Reason),
		backend,
	).Inc()
	if !r.auditEnabled || r.log == nil {
		return
	}
	fields := []zlogger.Field{
		zlogger.String("surface", string(observation.Surface)),
		zlogger.String("decision", string(observation.Decision)),
		zlogger.String("reason", string(observation.Reason)),
		zlogger.String("backend", backend),
	}
	if r.includeIdentity {
		if observation.Namespace != "" {
			fields = append(fields, zlogger.String("namespace", observation.Namespace))
		}
		if observation.ServiceAccount != "" {
			fields = append(fields, zlogger.String("service_account", observation.ServiceAccount))
		}
	}
	r.log(ctx, "workload authorization decision", fields...)
}

func validAuthorizationObservation(observation AuthorizationObservation) bool {
	if observation.Surface != AuthorizationSurfaceWebhook && observation.Surface != AuthorizationSurfaceSync {
		return false
	}
	switch {
	case observation.Decision == AuthorizationDecisionAllow && observation.Reason == AuthorizationReasonMatched:
		return true
	case observation.Decision == AuthorizationDecisionDeny && observation.Reason == AuthorizationReasonNoMatchingRule:
		return true
	case observation.Decision == AuthorizationDecisionDeny && observation.Reason == AuthorizationReasonNotInitialized:
		return true
	case observation.Decision == AuthorizationDecisionBypass && observation.Reason == AuthorizationReasonDisabled:
		return true
	default:
		return false
	}
}

func normalizeAuthorizationBackend(backend string) string {
	if backend == "vault" || backend == "aws" {
		return backend
	}
	return "unknown"
}

func recordAuthorization(ctx context.Context, options AuthorizationOptions, observation AuthorizationObservation) {
	if options.Recorder != nil {
		options.Recorder.Record(ctx, observation)
	}
}

// SafeErrorCategory 將operation error映射為不含resource metadata的固定分類。
func SafeErrorCategory(err error) string {
	switch {
	case errors.Is(err, ErrAuthorizationNotInitialized):
		return "authorization_not_initialized"
	case errors.Is(err, ErrAuthorizationDenied):
		return "authorization_denied"
	case errors.Is(err, ErrInvalidSecretReference):
		return "invalid_secret_reference"
	case errors.Is(err, ErrUnknownBackend):
		return "unknown_backend"
	case errors.Is(err, domain.ErrSecretNotFound):
		return "secret_not_found"
	case errors.Is(err, domain.ErrSecretFetchFailed):
		return "secret_fetch_failed"
	default:
		return "operation_failed"
	}
}

// AuthorizationOptions 控制 Webhook 與 Sync 的 workload policy enforcement。
type AuthorizationOptions struct {
	Enabled    bool
	Authorizer domain.SecretAuthorizer
	Recorder   AuthorizationDecisionRecorder
}
