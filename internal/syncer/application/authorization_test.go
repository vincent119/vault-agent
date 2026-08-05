package application

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/vincent119/zlogger"

	"vault-agent/internal/syncer/domain"
)

type recordingAuthorizationRecorder struct {
	observations []AuthorizationObservation
	events       *[]string
}

func (r *recordingAuthorizationRecorder) Record(_ context.Context, observation AuthorizationObservation) {
	r.observations = append(r.observations, observation)
	if r.events != nil {
		*r.events = append(*r.events, "authorization")
	}
}

func TestAuthorizationRecorder_NormalizesBackendAndControlsIdentityAudit(t *testing.T) {
	tests := []struct {
		name            string
		options         AuthorizationAuditOptions
		wantLogCalls    int
		wantFieldKeys   []string
		unwantedMarkers []string
	}{
		{name: "audit disabled", options: AuthorizationAuditOptions{}, wantLogCalls: 0},
		{
			name:          "audit without identity",
			options:       AuthorizationAuditOptions{Enabled: true},
			wantLogCalls:  1,
			wantFieldKeys: []string{"surface", "decision", "reason", "backend"},
			unwantedMarkers: []string{
				"namespace", "service_account", "secret.path", "keys", "rule_id", "uid",
			},
		},
		{
			name:          "audit with identity",
			options:       AuthorizationAuditOptions{Enabled: true, IncludeIdentity: true},
			wantLogCalls:  1,
			wantFieldKeys: []string{"surface", "decision", "reason", "backend", "namespace", "service_account"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := NewAuthorizationDecisionRecorder(tt.options).(*prometheusAuthorizationDecisionRecorder)
			var calls int
			var gotFields []zlogger.Field
			recorder.log = func(_ context.Context, _ string, fields ...zlogger.Field) {
				calls++
				gotFields = append(gotFields, fields...)
			}
			recorder.Record(context.Background(), AuthorizationObservation{
				Surface: AuthorizationSurfaceWebhook, Decision: AuthorizationDecisionAllow,
				Reason: AuthorizationReasonMatched, Backend: "customer-vault-cluster",
				Namespace: "team-a", ServiceAccount: "application",
			})

			if calls != tt.wantLogCalls {
				t.Fatalf("audit log calls = %d, want %d", calls, tt.wantLogCalls)
			}
			keys := make([]string, 0, len(gotFields))
			for _, field := range gotFields {
				keys = append(keys, field.Key)
				if field.Key == "backend" && field.String != "unknown" {
					t.Fatalf("backend audit value = %q, want unknown", field.String)
				}
			}
			for _, key := range tt.wantFieldKeys {
				if !slices.Contains(keys, key) {
					t.Fatalf("audit fields %v do not contain %q", keys, key)
				}
			}
			for _, marker := range tt.unwantedMarkers {
				if slices.Contains(keys, marker) {
					t.Fatalf("audit fields contain forbidden key %q", marker)
				}
			}
		})
	}
}

func TestAuthorizationRecorder_RejectsInvalidDecisionReasonPair(t *testing.T) {
	recorder := NewAuthorizationDecisionRecorder(AuthorizationAuditOptions{Enabled: true}).(*prometheusAuthorizationDecisionRecorder)
	logCalls := 0
	recorder.log = func(context.Context, string, ...zlogger.Field) { logCalls++ }
	recorder.Record(context.Background(), AuthorizationObservation{
		Surface: AuthorizationSurfaceWebhook, Decision: AuthorizationDecisionAllow,
		Reason: AuthorizationReasonDisabled, Backend: "vault",
	})
	if logCalls != 0 {
		t.Fatalf("invalid observation audit log calls = %d, want 0", logCalls)
	}
}

func TestAuthorizationRecorder_UnknownBackendDoesNotCreateRawLabel(t *testing.T) {
	marker := "customer-specific-backend"
	recorder := NewAuthorizationDecisionRecorder(AuthorizationAuditOptions{})
	recorder.Record(context.Background(), AuthorizationObservation{
		Surface: AuthorizationSurfaceWebhook, Decision: AuthorizationDecisionAllow,
		Reason: AuthorizationReasonMatched, Backend: marker,
	})
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	for _, family := range families {
		if family.GetName() != "vault_agent_authorization_decisions_total" {
			continue
		}
		for _, metric := range family.Metric {
			for _, label := range metric.Label {
				if label.GetValue() == marker {
					t.Fatalf("authorization metric contains raw backend label %q", marker)
				}
			}
		}
		return
	}
	t.Fatal("authorization decision metric family was not registered")
}

func TestAuthorizationRecorder_SyncIdentityDoesNotInventServiceAccount(t *testing.T) {
	recorder := NewAuthorizationDecisionRecorder(AuthorizationAuditOptions{Enabled: true, IncludeIdentity: true}).(*prometheusAuthorizationDecisionRecorder)
	var keys []string
	recorder.log = func(_ context.Context, _ string, fields ...zlogger.Field) {
		for _, field := range fields {
			keys = append(keys, field.Key)
		}
	}
	recorder.Record(context.Background(), AuthorizationObservation{
		Surface: AuthorizationSurfaceSync, Decision: AuthorizationDecisionAllow,
		Reason: AuthorizationReasonMatched, Backend: "vault", Namespace: "team-a",
	})
	if !slices.Contains(keys, "namespace") || slices.Contains(keys, "service_account") {
		t.Fatalf("sync audit fields = %v, want namespace without service_account", keys)
	}
}

func TestSafeErrorCategory_DoesNotExposeRawError(t *testing.T) {
	marker := "customer/production/database"
	if got := SafeErrorCategory(errors.New(marker)); got != "operation_failed" || got == marker {
		t.Fatalf("safe error category = %q, want operation_failed", got)
	}
	if got := SafeErrorCategory(domain.ErrSecretFetchFailed); got != "secret_fetch_failed" {
		t.Fatalf("safe fetch error category = %q, want secret_fetch_failed", got)
	}
}

func TestValidAuthorizationObservation(t *testing.T) {
	tests := []struct {
		name        string
		observation AuthorizationObservation
		want        bool
	}{
		{
			name: "allow matched",
			observation: AuthorizationObservation{Surface: AuthorizationSurfaceWebhook, Decision: AuthorizationDecisionAllow,
				Reason: AuthorizationReasonMatched},
			want: true,
		},
		{
			name: "deny no matching rule",
			observation: AuthorizationObservation{Surface: AuthorizationSurfaceSync, Decision: AuthorizationDecisionDeny,
				Reason: AuthorizationReasonNoMatchingRule},
			want: true,
		},
		{
			name: "deny not initialized",
			observation: AuthorizationObservation{Surface: AuthorizationSurfaceWebhook, Decision: AuthorizationDecisionDeny,
				Reason: AuthorizationReasonNotInitialized},
			want: true,
		},
		{
			name: "bypass disabled",
			observation: AuthorizationObservation{Surface: AuthorizationSurfaceSync, Decision: AuthorizationDecisionBypass,
				Reason: AuthorizationReasonDisabled},
			want: true,
		},
		{
			name: "invalid surface",
			observation: AuthorizationObservation{Surface: AuthorizationSurface("unknown"), Decision: AuthorizationDecisionAllow,
				Reason: AuthorizationReasonMatched},
		},
		{
			name: "invalid pair",
			observation: AuthorizationObservation{Surface: AuthorizationSurfaceWebhook, Decision: AuthorizationDecisionAllow,
				Reason: AuthorizationReasonDisabled},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := validAuthorizationObservation(tt.observation); got != tt.want {
				t.Fatalf("validAuthorizationObservation(%+v) = %v, want %v", tt.observation, got, tt.want)
			}
		})
	}
}

func TestSafeErrorCategory_AllFixedCategories(t *testing.T) {
	tests := []struct {
		err  error
		want string
	}{
		{err: ErrAuthorizationNotInitialized, want: "authorization_not_initialized"},
		{err: ErrAuthorizationDenied, want: "authorization_denied"},
		{err: ErrInvalidSecretReference, want: "invalid_secret_reference"},
		{err: ErrUnknownBackend, want: "unknown_backend"},
		{err: domain.ErrSecretNotFound, want: "secret_not_found"},
		{err: domain.ErrSecretFetchFailed, want: "secret_fetch_failed"},
		{err: errors.New("unknown"), want: "operation_failed"},
	}
	for _, tt := range tests {
		if got := SafeErrorCategory(tt.err); got != tt.want {
			t.Fatalf("SafeErrorCategory(%v) = %q, want %q", tt.err, got, tt.want)
		}
	}
}

func TestAuthorizationRecorder_NilRecorderIsSafe(t *testing.T) {
	var recorder *prometheusAuthorizationDecisionRecorder
	recorder.Record(context.Background(), AuthorizationObservation{})
	recordAuthorization(context.Background(), AuthorizationOptions{}, AuthorizationObservation{})
}
