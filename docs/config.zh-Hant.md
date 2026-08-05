# Vault-Agent 設定參考

本文件說明設定來源、服務端點、外部機密後端、讀取韌性、存取控制與 policy lifecycle。可直接使用的範例位於：

- [`configs/config.sample.yaml`](../configs/config.sample.yaml)
- [`configs/.env.example`](../configs/.env.example)
- [`configs/policy.sample.yaml`](../configs/policy.sample.yaml)
- [`configs/policies/`](../configs/policies/)

## 1. 設定載入方式

### 1.1 讀取優先序

同一欄位出現在多個來源時，優先序如下：

1. OS 環境變數
2. `configs/config.yaml`
3. 程式預設值

### 1.2 Listener 與 `app.port`

Vault-Agent 使用兩個實際 listeners。`app.port` 只保留作為相容性 metadata 與 log 欄位，不會 bind network port。

| 用途 | 設定 | 預設值 | 協定 |
| --- | --- | --- | --- |
| Admission Webhook | `webhook.port` | `8443` | HTTPS |
| 健康檢查、readiness、metrics | `operations.port` | `8081` | HTTP |
| 相容性 metadata | `app.port` | `8080` | 不建立 listener |

## 2. Application 與 Logging

### 2.1 `app`

| 欄位 | 說明 |
| --- | --- |
| `app.name` | 服務名稱，也是 telemetry service name |
| `app.env` | 執行環境，例如 `dev` 或 `prod` |
| `app.port` | 相容性 metadata，目前只寫入 log |

### 2.2 `log`

Vault-Agent 會把 `LogConfig` 轉成 zlogger v1.1.0 `ConfigPatch`，再交由 zlogger 正規化與驗證。

| 欄位 | 可用值與行為 |
| --- | --- |
| `log.level` | `debug`、`info`、`warn`、`error`、`fatal` |
| `log.format` | `console` 或 `json` |
| `log.outputs` | `console`、`file` 或兩者並用，至少一項且不得重複 |
| `log.log_path` | File output 的 base directory，預設 `./logs` |
| `log.file_name` | 安全的 leaf name，空值時依日期命名 |
| `log.add_caller` | 是否加入 caller 資訊 |
| `log.add_stacktrace` | 是否輸出 stacktrace |
| `log.development` | 是否啟用開發模式 |
| `log.color_enabled` | 是否啟用 console 顏色 |

`log.file_name` 不接受路徑分隔符、NUL、絕對路徑或 Windows drive prefix。未知的 level、format、output、重複 output 與不安全的 file name 都會使啟動失敗。

`app.env=prod` 時會強制套用：

- `format=json`
- `development=false`
- `color_enabled=false`

JSON output 不含 ANSI 顏色碼。新建的 log 目錄使用 `0700`，檔案使用 `0600`，既有物件的權限不會被修改。明確設定的 bool `false` 也會保留。

## 3. 外部機密後端

### 3.1 `vault`

Vault 使用 KV v2。兩種認證模式擇一設定：

| 模式 | 必要欄位 | 適用情境 |
| --- | --- | --- |
| 靜態 Token | `vault.address`、`vault.token`、`vault.mount_path` | 本機或測試環境 |
| Kubernetes Auth | `vault.address`、`vault.auth_k8s_path`、`vault.auth_k8s_role`、`vault.mount_path` | Kubernetes workload |

欄位說明：

- `vault.address`：Vault URL
- `vault.mount_path`：KV v2 mount，預設 `secret`
- `vault.token`：靜態 Vault token
- `vault.auth_k8s_path`：Vault Kubernetes Auth mount path，例如 `devops-eks`
- `vault.auth_k8s_role`：Vault role，例如 `vault-agent`

Kubernetes Auth 初次登入時會讀取 projected ServiceAccount token。Vault Secret read 回傳 `403` 時，程式會協調一次重新認證，重新讀取目前的 token file，再執行一次驗證讀取。

### 3.2 `aws`

| 欄位 | 說明 |
| --- | --- |
| `aws.region` | AWS Secrets Manager 所在 region |

AWS SDK 使用預設 credential chain。EKS 應透過 EKS Pod Identity 或 IRSA 提供 Pod 專屬權限。

## 4. Kubernetes 與背景同步

### 4.1 `k8s`

| 欄位 | 行為 |
| --- | --- |
| `k8s.kubeconfig` 為空 | 只嘗試 In-Cluster Config，不會讀取 `~/.kube/config` |
| `k8s.kubeconfig` 非空 | 使用指定的 kubeconfig 檔案 |
| `k8s.namespace` 為空 | Sync Worker 掃描目前 RBAC 可見的所有 namespaces |
| `k8s.namespace` 非空 | Sync Worker 只掃描指定 namespace |

Kustomize base 透過 `K8S_NAMESPACE=vault-agent` 啟用單一 namespace 模式，並以同一 namespace 的 RoleBinding 授予 Secret `get`、`list`、`update`。不要在只有 namespace-scoped RoleBinding 時將此值設為空。

### 4.2 `sync`

| 欄位 | 預設值 | 說明 |
| --- | --- | --- |
| `sync.interval_seconds` | `60` | Sync Worker 的掃描週期，單位為秒 |

沒有可用的 Kubernetes client 時，Sync Worker 不會啟動，Webhook 與 operations endpoints 仍可運作。

## 5. External Secret Fetch 韌性

`secret_fetch` 控制 Vault 與 AWS 讀取的總時間、retry、active operations 與 queue。限制分別套用到兩個 backends，不共用容量。

| 欄位 | 環境變數 | 預設值 | 說明 |
| --- | --- | --- | --- |
| `secret_fetch.timeout_seconds` | `SECRET_FETCH_TIMEOUT_SECONDS` | `4` | 單一 logical fetch 的完整時間預算 |
| `secret_fetch.max_attempts` | `SECRET_FETCH_MAX_ATTEMPTS` | `3` | 一般 adapter attempts，包含第一次讀取 |
| `secret_fetch.initial_backoff_milliseconds` | `SECRET_FETCH_INITIAL_BACKOFF_MILLISECONDS` | `100` | 第一次 retry 的 backoff 上限 |
| `secret_fetch.max_backoff_milliseconds` | `SECRET_FETCH_MAX_BACKOFF_MILLISECONDS` | `800` | 指數退避上限 |
| `secret_fetch.max_concurrent_requests` | `SECRET_FETCH_MAX_CONCURRENT_REQUESTS` | `16` | 每個 backend 的 active operation 上限 |
| `secret_fetch.max_queued_requests` | `SECRET_FETCH_MAX_QUEUED_REQUESTS` | `32` | 每個 backend 的 queue 上限，設為 `0` 時 active 滿即拒絕 |

完整 timeout 包含 queue wait、retry backoff、Vault Kubernetes reauthentication 與所有 attempts。Timeout、attempts、backoff 與 concurrency 必須大於 `0`，queue 不得小於 `0`，且 max backoff 不得小於 initial backoff。

### 5.1 Retry 與共享讀取

- Vault 與 AWS SDK 的內層 attempt 固定為 `1`，一般 retry 由 resilient fetcher 控制。
- 只有已分類的暫時性讀取錯誤可以重試。
- Not found、認證或授權失敗、invalid response 與 context cancellation 都不重試。
- 相同 backend、path 與 canonical keys 只共享正在執行的 operation。
- Operation 完成後立即移除，不快取成功值或錯誤。
- Vault Kubernetes Auth 的 `403` recovery 最多增加一次 Secret verification read，因此 Vault Secret read requests 上限為 `max_attempts + 1`。

## 6. Webhook 安全設定

外部機密讀取的 Webhook 路徑依序執行 caller authentication、AdmissionReview contract validation 與 workload authorization。

### 6.1 TLS 與 caller authentication

| 欄位 | 說明 |
| --- | --- |
| `tls.cert_file` | Webhook TLS certificate |
| `tls.key_file` | Webhook TLS private key |
| `webhook.auth_mode` | `mtls`、`bearer` 或 `disabled`，production 不接受 `disabled` |
| `webhook.client_ca_file` | mTLS client CA 檔案 |
| `webhook.allowed_principals` | mTLS 允許的 caller principals |
| `webhook.bearer_token_file` | Bearer token 檔案，不接受 token literal |

`webhook.auth_mode` 是字串 enum，不是 boolean。YAML 與環境變數必須使用 `"mtls"`、`"bearer"` 或 `"disabled"`。`true`、`false`、`"true"` 與 `"false"` 都是無效模式，會在啟動驗證時回報 `unsupported webhook.auth_mode`。

程式預設值是 `disabled`，但 Kubernetes base／prod manifests 會以 `WEBHOOK_AUTH_MODE=bearer` 覆寫。`app.env=prod` 時禁止使用 `disabled`。Bearer 模式還需要 `webhook.bearer_token_file` 指向存在且可讀取的檔案，檔案內容必須與 API Server 呼叫 Webhook 時送出的 bearer token 相同。

```yaml
webhook:
  auth_mode: "bearer"
  bearer_token_file: /etc/vault-agent/webhook-auth/token
```

### 6.2 Workload authorization

| 欄位 | 預設值 | 說明 |
| --- | --- | --- |
| `authorization.enabled` | `true` | 是否強制執行 workload policy |
| `authorization.policy_file` | 空字串 | 單一 policy YAML |
| `authorization.policy_dir` | 空字串 | 多個 policy YAML 所在目錄 |
| `authorization.reload_interval_seconds` | `30` | Policy 輪詢秒數，`0` 表示只在啟動時載入 |
| `authorization.audit.enabled` | `false` | 是否輸出結構化授權 audit log |
| `authorization.audit.include_identity` | `false` | 是否加入 namespace 與可取得的 ServiceAccount |

`policy_file` 與 `policy_dir` 必須二擇一。Kubernetes manifests 預設將 ConfigMap 掛載到 `/app/policy`，並設定 `AUTHORIZATION_POLICY_DIR=/app/policy`。目錄中的每個 `.yaml` 或 `.yml` 都會被視為獨立 policy 檔案。

`authorization.enabled=true` 時，至少要提供一個 policy source。兩個來源都為空，或同時設定兩個來源，都會使啟動驗證失敗。

停用 workload authorization 只會略過 namespace、ServiceAccount、backend、path 與 keys policy。Caller authentication、AdmissionReview validation、Vault 或 AWS backend policy，以及 Kubernetes RBAC 都不會因此停用。

## 7. Policy 載入與重載

### 7.1 發布規則

每個 Pod 會獨立讀取並驗證完整候選內容。來源在讀取期間保持一致，且所有規則都有效時，才會原子發布新的程序內 generation。Webhook 與 Sync Worker 共用該 generation。

以下情況會保留 last-known-good policy，readiness 也不會改變：

- YAML 或規則語意無效
- 來源正在切換
- Policy 目錄沒有 YAML 檔案
- 檔案讀取失敗

多個 Pods 可能因 ConfigMap propagation 與 polling 時間不同，短暫使用不同 generations。`reload_interval_seconds` 只代表 polling 間隔，不等於整個 Deployment 的最大收斂時間。

### 7.2 全部撤銷

撤銷全部權限時，部署一份有效的空規則 policy：

```yaml
version: v1
webhook_rules: []
sync_rules: []
```

刪除所有 policy 檔案會形成空目錄。系統會把它視為 reload failure，並繼續使用 last-known-good policy，因此不能用刪除檔案完成撤銷。

### 7.3 Policy metrics

| Metric | 用途 |
| --- | --- |
| `vault_agent_authorization_enforcement_enabled` | 目前是否強制執行 authorization |
| `vault_agent_policy_generation` | 該 Pod 成功發布的程序內 generation |
| `vault_agent_policy_reload_total{result="success|unchanged|failure"}` | Policy reload 結果 |
| `vault_agent_policy_last_reload_success_unixtime` | 最近成功發布 policy 的 Unix time |

`vault_agent_policy_generation` 不是跨 Pod policy identity。判斷 replicas 是否收斂時，應同時檢查 reload failure 與最近成功時間。

## 8. Metrics、Tracing 與 Audit

### 8.1 `metrics`

| 欄位 | 說明 |
| --- | --- |
| `metrics.enabled` | 是否提供 `/metrics` |
| `metrics.basic_auth` | `user:password`，非空時啟用 HTTP Basic Auth |

授權決策記錄於 `vault_agent_authorization_decisions_total{surface,decision,reason,backend}`。固定 taxonomy 共有 24 組 series，不包含 namespace、ServiceAccount、path、keys、RuleID、resource name、UID 或 error text。

### 8.2 `telemetry`

| 欄位 | 說明 |
| --- | --- |
| `telemetry.enabled` | Tracing 開關 |
| `telemetry.otlp_endpoint` | 空字串使用 stdout exporter，非空則使用 OTLP exporter |
| `telemetry.otlp_transport` | `grpc` 或 `http`，預設 `grpc` |
| `telemetry.otlp_compression` | `none` 或 `gzip` |
| `telemetry.otlp_headers` | 逗號分隔的 `key=value` headers |
| `telemetry.otlp_basic_auth` | OTLP Basic Auth，格式為 `user:password` |

gRPC 通常使用 port `4317`，HTTP 通常使用 port `4318`。兩種 transports 都支援 OTLP Basic Auth。

### 8.3 Authorization audit

Audit 啟用且 `include_identity=false` 時，只輸出 `surface`、`decision`、`reason` 與 `backend`。開啟 identity 後，Webhook 可增加 namespace 與 ServiceAccount，Sync 只增加 namespace。

任何模式都不輸出 secret path、keys、RuleID、policy fingerprint、credential 或 raw backend error。啟用 identity audit 前，應先設定集中式日誌的 retention、容量與最小讀取權限。

## 9. 部署前驗證

使用同一個 Vault-Agent binary 驗證單檔或整個目錄：

```bash
vault-agent policy validate --file configs/policy.sample.yaml
vault-agent policy validate --dir configs/policies
```

此指令不會載入 application config，也不會初始化 Vault、AWS 或 Kubernetes clients。

| Exit code | 意義 |
| --- | --- |
| `0` | Policy 有效 |
| `1` | Policy 格式或語意錯誤 |
| `2` | Command 或 flags 使用錯誤 |

錯誤只包含檔名、規則位置、rule ID 與錯誤類型，不會輸出 path prefixes、templates、keys 或完整 YAML。
