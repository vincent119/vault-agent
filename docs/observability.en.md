# Observability (English)

Vault-Agent exposes health checks and Prometheus metrics from the HTTP operations listener. The baseline manifests use port `8081` without TLS. The admission webhook has a separate HTTPS listener on port `8443`.

## Metrics (Prometheus)

- `/metrics` is enabled by default. Set `metrics.enabled` to `false` to disable it.
- When `metrics.basic_auth` contains `user:password`, `/metrics` requires HTTP Basic Auth.
- `/healthz` reports process liveness. `/readyz` reports whether both listeners are bound and able to serve.

### Metric groups

| Area | Metrics |
| --- | --- |
| Admission | `vault_agent_mutate_requests_total` |
| Security gates | `vault_agent_admission_security_decisions_total`, `vault_agent_authorization_decisions_total` |
| External fetch | `vault_agent_secret_fetch_requests_total`, `vault_agent_secret_fetch_duration_seconds`, `vault_agent_secret_fetch_retries_total`, `vault_agent_secret_fetch_shared_total`, `vault_agent_secret_fetch_inflight`, `vault_agent_secret_fetch_queue_depth` |
| Background sync | `vault_agent_sync_errors_total` |
| Policy state | `vault_agent_authorization_enforcement_enabled`, `vault_agent_policy_generation`, `vault_agent_policy_reload_total`, `vault_agent_policy_last_reload_success_unixtime` |

Security and fetch metrics use fixed, low-cardinality labels. They do not contain a namespace, ServiceAccount, secret path, key, token, request body, or raw backend error.

### Prometheus scrape configuration

The following block belongs under Prometheus `scrape_configs`. It is not a Prometheus Operator `ServiceMonitor` resource.

```yaml
- job_name: "vault-agent"
  scheme: http
  metrics_path: "/metrics"
  scrape_interval: 30s
  scrape_timeout: 10s
  static_configs:
    - targets: ["vault-agent.vault-agent.svc.cluster.local:8081"]
      labels:
        environment: production
  # When metrics.basic_auth is enabled, mount the password into Prometheus.
  # basic_auth:
  #   username: metrics-user
  #   password_file: /etc/prometheus/secrets/vault-agent-metrics-password
```

Keep the password in a Kubernetes Secret or the monitoring platform's secret store. Do not put it directly in Prometheus configuration tracked by Git.

### Grafana dashboard

Import [`docs/Grafana/vault-agent-dashbord.json`](Grafana/vault-agent-dashbord.json) from Grafana's **Dashboards > Import** page, then select the Prometheus data source used for this service.

## Tracing (OpenTelemetry)

- `telemetry.enabled` enables tracing.
- An empty `telemetry.otlp_endpoint` selects the stdout exporter for local development.
- A non-empty endpoint uses `telemetry.otlp_transport`: `grpc` by default or `http`.
- `telemetry.otlp_compression` accepts `none` or `gzip`.
- `telemetry.otlp_headers` accepts comma-separated `key=value` headers.
- `telemetry.otlp_basic_auth` accepts `user:password` for either OTLP transport.

Treat OTLP headers and Basic Auth values as credentials. Supply them through a Kubernetes Secret rather than a ConfigMap or committed manifest.

## Logging (zlogger)

`log.*` is loaded from the YAML configuration and can be overridden with `LOG_*` environment variables. The webhook propagates `X-Request-ID` through context-aware log calls so one admission request can be followed across layers.

Logger initialization uses the zlogger v1.1 `ConfigPatch` contract. Invalid levels, formats, outputs, duplicate outputs, or unsafe file names stop startup. JSON output contains no ANSI color codes. File output creates directories with mode `0700` and files with mode `0600`.

Shutdown writes the final application log, calls `Sync`, and then releases logger resources. A `Sync` failure is reported while cleanup still runs.
