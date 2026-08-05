# 設定（Config）— 繁體中文

## 讀取優先序

Vault-Agent 的設定讀取優先序為：

1. **OS 環境變數**
2. `configs/config.yaml`
3. 預設值

範例請見：

- `configs/config.sample.yaml`
- `configs/.env.example`

## 設定欄位

### `app`

- `app.name`：服務名稱（用於 telemetry service name）
- `app.port`：HTTP server port（預設 8080）
- `app.env`：`dev` / `prod`（影響 log 預設輸出格式）

### `log`

對應 `github.com/vincent119/zlogger` v1.1.0。vault-agent會將已解析的`LogConfig`轉成`ConfigPatch`，再由zlogger正規化並嚴格驗證：

- `log.level`：`debug/info/warn/error/fatal`
- `log.format`：`console/json`
- `log.outputs`：`[console]`、`["file"]`或混用；至少一項，只接受`console/file`且不得重複
- `log.log_path`：file output的base directory；未提供時使用`./logs`
- `log.file_name`：file output的安全leaf name，禁止路徑分隔符、NUL、絕對路徑及Windows drive prefix；空值依日期命名
- `log.add_caller`：是否顯示 caller
- `log.add_stacktrace`：是否輸出 stacktrace
- `log.development`：開發模式
- `log.color_enabled`：console 顏色

> `app.env=prod` 時會覆寫部分行為（強制 `format=json`、`development=false`、`color_enabled=false`），避免 production console/color/development 設定誤用。

未知level／format／output、重複output與不安全`file_name`會讓logger初始化失敗並停止server啟動，不會靜默fallback。明確的bool `false`會被保留。JSON輸出不會包含ANSI顏色控制碼；新建file output目錄與檔案使用zlogger安全預設權限`0700`與`0600`，既有物件權限不會被修改。

### `vault`

Vault KV v2 設定與認證（二擇一）：

- `vault.address`：Vault URL
- `vault.mount_path`：KV v2 mount（預設 `secret`）
- **Token（本機/dev）**
  - `vault.token`
- **Kubernetes Auth（K8s）**
  - `vault.auth_k8s_path`：Vault 內 K8s auth mount path（例：`devops-eks`）
  - `vault.auth_k8s_role`：Vault role（例：`vault-agent`）

### `aws`

- `aws.region`：AWS region

### `k8s`

- `k8s.kubeconfig`
  - 空字串：**只嘗試 In-Cluster Config**（不會預設讀 `~/.kube/config`）
  - 非空：使用指定 kubeconfig 檔案路徑
- `k8s.namespace`：限制 Sync Worker 掃描 namespace（空字串表示全部）

### `sync`

- `sync.interval_seconds`：Sync Worker 週期秒數（預設 60）

### `secret_fetch`

- `secret_fetch.timeout_seconds`：單一 logical fetch 的總預算，預設 `4` 秒；涵蓋 bulkhead queue、retry backoff、Vault Kubernetes re-auth 與所有 attempts
- `secret_fetch.max_attempts`：一般 adapter 最大嘗試次數，預設 `3`，包含第一次讀取；設為 `1` 時不執行一般 retry
- `secret_fetch.initial_backoff_milliseconds`：第一次 retry 的 backoff 上限，預設 `100` 毫秒
- `secret_fetch.max_backoff_milliseconds`：指數退避上限，預設 `800` 毫秒，必須大於等於 initial backoff
- `secret_fetch.max_concurrent_requests`：每個 backend 的 active operation 上限，預設 `16`
- `secret_fetch.max_queued_requests`：每個 backend 的排隊上限，預設 `32`；設為 `0` 時 active 滿即 fail fast

對應環境變數為 `SECRET_FETCH_TIMEOUT_SECONDS`、`SECRET_FETCH_MAX_ATTEMPTS`、`SECRET_FETCH_INITIAL_BACKOFF_MILLISECONDS`、`SECRET_FETCH_MAX_BACKOFF_MILLISECONDS`、`SECRET_FETCH_MAX_CONCURRENT_REQUESTS`、`SECRET_FETCH_MAX_QUEUED_REQUESTS`。Timeout、attempts、backoff與concurrency必須大於0；queue不得為負數，否則啟動時設定驗證失敗。

Vault與AWS各自擁有獨立active及queue容量。一個backend飽和不會占用另一個backend的token。相同backend、path與canonical keys只會合併正在進行中的讀取；operation完成後立即移除，不會快取成功值或錯誤，因此後續讀取仍會重新存取外部backend。

Vault與AWS SDK內層attempt固定為1，由resilient fetcher統一控制一般retry。Vault Kubernetes auth遇到403時最多執行一次收斂後的重新認證與一次Secret驗證讀取，所以一般adapter attempts上限為`max_attempts`，Vault Secret read requests最多為`max_attempts + 1`。只有typed/status-classified暫時性讀取失敗可重試；not found、認證／授權、invalid response與context取消不重試。

### `telemetry`

- `telemetry.enabled`：開關
- `telemetry.otlp_endpoint`：空字串 => stdout exporter；非空 => OTLP exporter（依 `otlp_transport` 選 gRPC 或 HTTP）
- `telemetry.otlp_transport`：`grpc`（預設，port 4317）或 `http`（port 4318）
- `telemetry.otlp_compression`：`none` 或 `gzip`
- `telemetry.otlp_headers`：認證等 header，格式 `key1=value1,key2=value2`
- `telemetry.otlp_basic_auth`：對 OTLP 收集器 Basic 認證，格式 `user:password`（gRPC/HTTP 皆支援）

### `metrics`

- `metrics.enabled`：開關
- `metrics.basic_auth`：非空時為 `user:password`，對 `/metrics` 啟用 HTTP Basic Auth

### `tls`

若要對外提供 HTTPS webhook：

- `tls.cert_file`
- `tls.key_file`

### Webhook 認證與 workload 授權

- `webhook.port`：Webhook listener，預設 `8443`
- `webhook.auth_mode`：`mtls`、`bearer` 或 `disabled`；production 不允許 `disabled`
- `webhook.client_ca_file`、`webhook.allowed_principals`：mTLS client 驗證設定
- `webhook.bearer_token_file`：bearer token 檔案，不接受 token literal
- `operations.port`：health、readiness、metrics listener，預設 `8081`
- `authorization.enabled`：是否強制 workload policy，預設 `true`
- `authorization.policy_file`：單一 policy YAML
- `authorization.policy_dir`：多檔 policy 目錄，與 `policy_file` 二擇一
- `authorization.reload_interval_seconds`：policy 重載輪詢秒數，預設 `30`；設為 `0` 時停用 hot reload，僅在啟動時載入；負數會使設定驗證失敗
- `authorization.audit.enabled`：是否輸出結構化授權決策 audit，預設 `false`
- `authorization.audit.include_identity`：是否在 audit 加入 namespace 與可用的 ServiceAccount，預設 `false`；只能在 audit 啟用時設為 `true`

授權結果固定記錄於 `vault_agent_authorization_decisions_total{surface,decision,reason,backend}`。固定 taxonomy 只會建立 24 組 series：兩個 surface、四組合法 decision/reason、三個正規化 backend。Metrics 不包含 namespace、ServiceAccount、path、keys、RuleID、resource name、UID 或 error text。

Audit 啟用但未啟用 identity 時，只輸出 `surface`、`decision`、`reason`、`backend`。啟用 identity 後，Webhook 可增加 namespace 與 ServiceAccount，Sync 只增加 namespace。任何模式都不輸出 secret path、keys、RuleID、policy fingerprint、credential 或 raw backend error。Identity audit 會增加日誌量與個資／租戶識別資料，部署環境必須另外設定 retention 與最小讀取權限。

Kubernetes deployment 預設將 policy ConfigMap 唯讀掛載至 `/app/policy`，並以 `AUTHORIZATION_POLICY_DIR=/app/policy` 啟用多檔載入。ConfigMap 中每個 `.yaml` 或 `.yml` key 會成為目錄內的獨立 policy 檔案。掛載使用目錄而非 `subPath`，讓 kubelet 能更新 projected volume。

啟用 hot reload 時，每個 Pod 會獨立輪詢並完整驗證候選內容，確認來源 generation 在讀取期間沒有改變後才原子切換。Webhook 與 sync worker 共用同一份程序內 generation；多 Pod 之間仍可能因 Kubernetes ConfigMap propagation 與輪詢時間不同而短暫使用不同 generation，總生效時間不等同於 `reload_interval_seconds`。

重載內容無效、來源正在切換、目錄沒有 YAML 或讀取失敗時，Pod 會保留 last-known-good policy，readiness 不會因此失敗。這可避免格式錯誤造成服務中斷，但也表示無效的撤銷更新不會生效，因此部署前必須先執行 policy validation，並監控：

- `vault_agent_policy_generation`：該 Pod 的程序內 generation，不能作為跨 Pod policy identity
- `vault_agent_policy_reload_total{result="success|unchanged|failure"}`：固定結果分類的重載次數
- `vault_agent_policy_last_reload_success_unixtime`：最近成功發布 policy 的時間

若要撤銷全部權限，必須部署保留 `version: v1` 且 `webhook_rules`、`sync_rules` 都是空集合的有效 YAML。刪除全部 policy 檔案形成空目錄屬於重載失敗，會繼續使用 last-known-good policy。

部署前可使用同一個 binary 驗證單檔或整個目錄，不會載入 application config 或初始化外部 client：

```bash
vault-agent policy validate --file configs/policy.sample.yaml
vault-agent policy validate --dir configs/policies
```

成功時 exit code 為 `0`；policy 格式或語意錯誤為 `1`；command 或 flags 使用錯誤為 `2`。錯誤只包含檔名、規則位置、rule ID 與錯誤類型，不會輸出 path prefixes、templates、keys 或完整 YAML。

停用 authorization 只會略過 namespace、ServiceAccount 與 path policy；caller authentication、AdmissionReview validation 與 RBAC 不會停用。範例見 `configs/policy.sample.yaml` 與 `configs/policies/`。
