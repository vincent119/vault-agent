# 可觀測性（繁體中文）

Vault-Agent 透過 HTTP operations listener 提供健康檢查與 Prometheus metrics。基礎部署使用未啟用 TLS 的 `8081` port。Admission Webhook 則使用獨立的 HTTPS `8443` listener。

## Metrics（Prometheus）

- `/metrics` 預設啟用，可將 `metrics.enabled` 設為 `false` 關閉。
- `metrics.basic_auth` 設為 `user:password` 後，存取 `/metrics` 必須通過 HTTP Basic Auth。
- `/healthz` 反映 process 是否存活。`/readyz` 反映兩個 listeners 是否都已綁定並可提供服務。

### 指標群組

| 範圍 | Metrics |
| --- | --- |
| Admission | `vault_agent_mutate_requests_total` |
| 安全閘門 | `vault_agent_admission_security_decisions_total`、`vault_agent_authorization_decisions_total` |
| 外部機密讀取 | `vault_agent_secret_fetch_requests_total`、`vault_agent_secret_fetch_duration_seconds`、`vault_agent_secret_fetch_retries_total`、`vault_agent_secret_fetch_shared_total`、`vault_agent_secret_fetch_inflight`、`vault_agent_secret_fetch_queue_depth` |
| 背景同步 | `vault_agent_sync_errors_total` |
| Policy 狀態 | `vault_agent_authorization_enforcement_enabled`、`vault_agent_policy_generation`、`vault_agent_policy_reload_total`、`vault_agent_policy_last_reload_success_unixtime` |

安全與讀取指標只使用固定、低基數 labels，不包含 namespace、ServiceAccount、secret path、key、token、request body 或 backend 原始錯誤。

### Prometheus scrape 設定

以下內容應放在 Prometheus 的 `scrape_configs`，不是 Prometheus Operator 的 `ServiceMonitor` resource。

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
  # 啟用 metrics.basic_auth 時，將密碼掛載到 Prometheus。
  # basic_auth:
  #   username: metrics-user
  #   password_file: /etc/prometheus/secrets/vault-agent-metrics-password
```

密碼應放在 Kubernetes Secret 或監控平台的 secret store，不要直接寫進由 Git 管理的 Prometheus 設定。

### Grafana 儀表板

在 Grafana 的 **Dashboards > Import** 頁面匯入 [`docs/Grafana/vault-agent-dashbord.json`](Grafana/vault-agent-dashbord.json)，再選擇此服務使用的 Prometheus data source。

## Tracing（OpenTelemetry）

- `telemetry.enabled` 控制 tracing 開關。
- `telemetry.otlp_endpoint` 為空時，使用適合本機開發的 stdout exporter。
- endpoint 非空時，依 `telemetry.otlp_transport` 使用預設的 `grpc` 或 `http`。
- `telemetry.otlp_compression` 接受 `none` 或 `gzip`。
- `telemetry.otlp_headers` 接受以逗號分隔的 `key=value` headers。
- `telemetry.otlp_basic_auth` 接受 `user:password`，兩種 OTLP transport 都可使用。

OTLP headers 與 Basic Auth 值屬於 credential，應透過 Kubernetes Secret 提供，避免放入 ConfigMap 或提交至版本庫的 manifest。

## Logging（zlogger）

`log.*` 從 YAML 設定載入，也可由 `LOG_*` 環境變數覆寫。Webhook 會透過 context-aware log calls 傳遞 `X-Request-ID`，方便跨層追蹤同一筆 admission request。

Logger 使用 zlogger v1.1 `ConfigPatch` contract 初始化。無效的 level、format、output、重複 output 或不安全的 file name 會使啟動失敗。JSON output 不含 ANSI 顏色碼。file output 建立的目錄權限為 `0700`，檔案權限為 `0600`。

關機流程會先寫入最後一筆 application log，再執行 `Sync` 與資源清理。即使 `Sync` 失敗，cleanup 仍會執行。
