package metrics

import (
	"fmt"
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
