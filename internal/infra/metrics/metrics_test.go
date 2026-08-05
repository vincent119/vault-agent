package metrics

import (
	"fmt"
	"maps"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

func gatherMetricFamily(t *testing.T, name string) int {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	for _, family := range families {
		if family.GetName() == name {
			return len(family.Metric)
		}
	}
	t.Fatalf("metric family %q was not registered", name)
	return 0
}

func TestInitMetrics_InitializesFixedPolicyReloadResults(t *testing.T) {
	InitMetrics()
	if count := gatherMetricFamily(t, "vault_agent_policy_reload_total"); count != 3 {
		t.Fatalf("policy reload result series = %d, want 3", count)
	}
}

func TestInitMetrics_InitializesFixedAuthorizationDecisionSeries(t *testing.T) {
	InitMetrics()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	for _, family := range families {
		if family.GetName() != "vault_agent_authorization_decisions_total" {
			continue
		}
		if len(family.Metric) != 24 {
			t.Fatalf("authorization decision series = %d, want 24", len(family.Metric))
		}
		seen := make(map[string]struct{}, 24)
		for _, metric := range family.Metric {
			labels := map[string]string{}
			for _, label := range metric.Label {
				labels[label.GetName()] = label.GetValue()
			}
			key := fmt.Sprintf("%s/%s/%s/%s", labels["surface"], labels["decision"], labels["reason"], labels["backend"])
			seen[key] = struct{}{}
		}
		if len(seen) != 24 {
			t.Fatalf("unique authorization decision series = %d, want 24", len(seen))
		}
		return
	}
	t.Fatal("authorization decision metric family was not registered")
}

func TestInitMetrics_InitializesFixedAdmissionSecuritySeries(t *testing.T) {
	InitMetrics()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	for _, family := range families {
		if family.GetName() != "vault_agent_admission_security_decisions_total" {
			continue
		}
		if len(family.Metric) != 14 {
			t.Fatalf("admission security series = %d, want 14", len(family.Metric))
		}
		seen := make(map[string]struct{}, 14)
		for _, metric := range family.Metric {
			labels := map[string]string{}
			for _, label := range metric.Label {
				labels[label.GetName()] = label.GetValue()
			}
			if len(labels) != 3 {
				t.Fatalf("admission security label count = %d, want 3", len(labels))
			}
			key := fmt.Sprintf("%s/%s/%s", labels["gate"], labels["decision"], labels["reason"])
			seen[key] = struct{}{}
		}
		if len(seen) != 14 {
			t.Fatalf("unique admission security series = %d, want 14", len(seen))
		}
		expected := []string{
			"caller_authentication/allow/authenticated",
			"caller_authentication/deny/authentication_failed",
			"caller_authentication/deny/not_configured",
			"caller_authentication/deny/access_disabled",
			"admission_contract/allow/valid",
			"admission_contract/deny/decode_failed",
			"admission_contract/deny/invalid_type_meta",
			"admission_contract/deny/missing_request_fields",
			"admission_contract/deny/invalid_resource",
			"admission_contract/deny/invalid_kind",
			"admission_contract/deny/invalid_operation",
			"admission_contract/deny/missing_namespace",
			"admission_contract/deny/invalid_object",
			"admission_contract/deny/namespace_mismatch",
		}
		for _, tuple := range expected {
			if _, ok := seen[tuple]; !ok {
				t.Fatalf("admission security series do not contain %q", tuple)
			}
		}
		return
	}
	t.Fatal("admission security metric family was not registered")
}

func TestInitMetrics_KeepsSecurityAndAuthorizationTaxonomiesSeparate(t *testing.T) {
	InitMetrics()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	wantLabels := map[string]map[string]struct{}{
		"vault_agent_admission_security_decisions_total": {"gate": {}, "decision": {}, "reason": {}},
		"vault_agent_authorization_decisions_total":      {"surface": {}, "decision": {}, "reason": {}, "backend": {}},
	}
	for _, family := range families {
		expected, ok := wantLabels[family.GetName()]
		if !ok || len(family.Metric) == 0 {
			continue
		}
		got := make(map[string]struct{}, len(family.Metric[0].Label))
		for _, label := range family.Metric[0].Label {
			got[label.GetName()] = struct{}{}
		}
		if !maps.Equal(got, expected) {
			t.Fatalf("metric %q labels = %v, want %v", family.GetName(), got, expected)
		}
		delete(wantLabels, family.GetName())
	}
	if len(wantLabels) != 0 {
		t.Fatalf("missing metric families: %v", wantLabels)
	}
}

func TestRecordInitialPolicyGeneration(t *testing.T) {
	PolicyGeneration.Set(0)
	PolicyLastReloadSuccessUnixTime.Set(0)
	RecordInitialPolicyGeneration()

	if count := gatherMetricFamily(t, "vault_agent_policy_generation"); count != 1 {
		t.Fatalf("policy generation series = %d, want 1", count)
	}
	if count := gatherMetricFamily(t, "vault_agent_policy_last_reload_success_unixtime"); count != 1 {
		t.Fatalf("policy last reload success series = %d, want 1", count)
	}
}

func TestInitMetrics_InitializesFixedSecretFetchSeries(t *testing.T) {
	InitMetrics()
	want := map[string]int{
		"vault_agent_secret_fetch_requests_total": 12,
		"vault_agent_secret_fetch_retries_total":  2,
		"vault_agent_secret_fetch_shared_total":   2,
		"vault_agent_secret_fetch_inflight":       2,
		"vault_agent_secret_fetch_queue_depth":    2,
	}
	for name, count := range want {
		if got := gatherMetricFamily(t, name); got != count {
			t.Fatalf("metric %q series = %d, want %d", name, got, count)
		}
	}
}
