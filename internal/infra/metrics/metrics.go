// Package metrics 提供 Prometheus 指標定義，用於監控 Vault Agent 的運行狀態。
package metrics

import (
	"encoding/base64"
	"net/http"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

const (
	SecretFetchBackendVault = "vault"
	SecretFetchBackendAWS   = "aws"

	SecretFetchResultSuccess    = "success"
	SecretFetchResultNotFound   = "not_found"
	SecretFetchResultFailed     = "failed"
	SecretFetchResultTimeout    = "timeout"
	SecretFetchResultCanceled   = "canceled"
	SecretFetchResultOverloaded = "overloaded"
)

var (
	// MutateRequestsTotal 紀錄 Webhook 收到請求的次數
	MutateRequestsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "vault_agent_mutate_requests_total",
			Help: "Total number of mutating webhook requests received",
		},
		[]string{"status"}, // 例: success, error
	)

	// SyncErrorsTotal 紀錄背景同步時發生的錯誤次數
	SyncErrorsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "vault_agent_sync_errors_total",
			Help: "Total number of background sync errors",
		},
		[]string{"source"}, // 例: vault, aws
	)

	// SecretFetchDuration 紀錄從外部機密系統拉取資料的耗時
	SecretFetchDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "vault_agent_secret_fetch_duration_seconds",
			Help:    "Duration of fetching secrets from backends",
			Buckets: prometheus.DefBuckets,
		},
		[]string{"backend"}, // 例: vault, aws
	)

	// SecretFetchRequestsTotal 依固定backend與最終結果記錄每個caller的logical fetch。
	SecretFetchRequestsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "vault_agent_secret_fetch_requests_total",
		Help: "Total number of logical secret fetch requests",
	}, []string{"backend", "result"})

	// SecretFetchRetriesTotal 記錄decorator排定的一般retry次數。
	SecretFetchRetriesTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "vault_agent_secret_fetch_retries_total",
		Help: "Total number of secret fetch retries",
	}, []string{"backend"})

	// SecretFetchSharedTotal 記錄加入既有in-flight operation的caller次數。
	SecretFetchSharedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "vault_agent_secret_fetch_shared_total",
		Help: "Total number of secret fetch requests sharing an in-flight operation",
	}, []string{"backend"})

	// SecretFetchInflight 表示實際占用backend active slot的operation數。
	SecretFetchInflight = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "vault_agent_secret_fetch_inflight",
		Help: "Current number of active secret fetch operations",
	}, []string{"backend"})

	// SecretFetchQueueDepth 表示已接受且正在等待active slot的operation數。
	SecretFetchQueueDepth = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "vault_agent_secret_fetch_queue_depth",
		Help: "Current number of queued secret fetch operations",
	}, []string{"backend"})

	// AuthorizationEnforcementEnabled 表示 workload policy 是否強制執行。
	AuthorizationEnforcementEnabled = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "vault_agent_authorization_enforcement_enabled",
		Help: "Whether workload authorization policy enforcement is enabled",
	})

	// PolicyGeneration 表示目前程序內成功發布的 policy generation。
	PolicyGeneration = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "vault_agent_policy_generation",
		Help: "Current process-local workload policy generation",
	})

	// PolicyReloadTotal 依固定結果分類 policy reload 次數。
	PolicyReloadTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "vault_agent_policy_reload_total",
		Help: "Total number of workload policy reload attempts",
	}, []string{"result"})

	// PolicyLastReloadSuccessUnixTime 表示最近成功發布 policy 的 Unix timestamp。
	PolicyLastReloadSuccessUnixTime = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "vault_agent_policy_last_reload_success_unixtime",
		Help: "Unix timestamp of the last successfully published workload policy",
	})

	// AuthorizationDecisionsTotal 依固定低基數維度記錄 workload authorization 結果。
	AuthorizationDecisionsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "vault_agent_authorization_decisions_total",
		Help: "Total number of workload authorization decisions",
	}, []string{"surface", "decision", "reason", "backend"})

	// AdmissionSecurityDecisionsTotal 記錄delivery security gate的固定低基數結果。
	AdmissionSecurityDecisionsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "vault_agent_admission_security_decisions_total",
		Help: "Total number of admission security gate decisions",
	}, []string{"gate", "decision", "reason"})
)

// InitMetrics 預先初始化所有已知 label 組合，確保指標在首次請求前即出現於 /metrics。
func InitMetrics() {
	// 預先建立 MutateRequestsTotal 的 label 組合，避免 webhook 未觸發時指標不存在
	MutateRequestsTotal.WithLabelValues("success").Add(0)
	MutateRequestsTotal.WithLabelValues("error").Add(0)

	// 預先建立 SyncErrorsTotal 的 label 組合
	SyncErrorsTotal.WithLabelValues("vault").Add(0)
	SyncErrorsTotal.WithLabelValues("aws").Add(0)

	for _, backend := range []string{SecretFetchBackendVault, SecretFetchBackendAWS} {
		for _, result := range []string{
			SecretFetchResultSuccess,
			SecretFetchResultNotFound,
			SecretFetchResultFailed,
			SecretFetchResultTimeout,
			SecretFetchResultCanceled,
			SecretFetchResultOverloaded,
		} {
			SecretFetchRequestsTotal.WithLabelValues(backend, result).Add(0)
		}
		SecretFetchRetriesTotal.WithLabelValues(backend).Add(0)
		SecretFetchSharedTotal.WithLabelValues(backend).Add(0)
		SecretFetchInflight.WithLabelValues(backend).Set(0)
		SecretFetchQueueDepth.WithLabelValues(backend).Set(0)
	}

	for _, result := range []string{"success", "unchanged", "failure"} {
		PolicyReloadTotal.WithLabelValues(result).Add(0)
	}

	pairs := [][2]string{
		{"allow", "matched"},
		{"deny", "no_matching_rule"},
		{"deny", "not_initialized"},
		{"bypass", "disabled"},
	}
	for _, surface := range []string{"webhook", "sync"} {
		for _, pair := range pairs {
			for _, backend := range []string{"vault", "aws", "unknown"} {
				AuthorizationDecisionsTotal.WithLabelValues(surface, pair[0], pair[1], backend).Add(0)
			}
		}
	}

	admissionSecurityTuples := [][3]string{
		{"caller_authentication", "allow", "authenticated"},
		{"caller_authentication", "deny", "authentication_failed"},
		{"caller_authentication", "deny", "not_configured"},
		{"caller_authentication", "deny", "access_disabled"},
		{"admission_contract", "allow", "valid"},
		{"admission_contract", "deny", "decode_failed"},
		{"admission_contract", "deny", "invalid_type_meta"},
		{"admission_contract", "deny", "missing_request_fields"},
		{"admission_contract", "deny", "invalid_resource"},
		{"admission_contract", "deny", "invalid_kind"},
		{"admission_contract", "deny", "invalid_operation"},
		{"admission_contract", "deny", "missing_namespace"},
		{"admission_contract", "deny", "invalid_object"},
		{"admission_contract", "deny", "namespace_mismatch"},
	}
	for _, tuple := range admissionSecurityTuples {
		AdmissionSecurityDecisionsTotal.WithLabelValues(tuple[0], tuple[1], tuple[2]).Add(0)
	}
}

// RecordInitialPolicyGeneration 記錄 startup 完成的第一個有效 policy generation。
func RecordInitialPolicyGeneration() {
	PolicyGeneration.Set(1)
	PolicyLastReloadSuccessUnixTime.Set(float64(time.Now().Unix()))
}

// WrapWithBasicAuth 若 basicAuth 非空（格式為 "user:password"），則用 Basic Auth 保護 next；空字串則直接回傳 next。
func WrapWithBasicAuth(next http.Handler, basicAuth string) http.Handler {
	if basicAuth == "" {
		return next
	}
	expected := "Basic " + base64.StdEncoding.EncodeToString([]byte(basicAuth))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const prefix = "Basic "
		s := r.Header.Get("Authorization")
		if s == "" || !strings.HasPrefix(s, prefix) {
			w.Header().Set("WWW-Authenticate", `Basic realm="metrics"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		got := strings.TrimSpace(s)
		if got != expected {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
