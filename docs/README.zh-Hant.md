# Vault-Agent 文件（繁體中文）

本文件為 Vault-Agent 的正式說明入口（繁中與英文分檔）。
若你要英文版，請見 [`docs/README.en.md`](README.en.md)。

## 目錄

- [Vault-Agent 文件（繁體中文）](#vault-agent-文件繁體中文)
  - [目錄](#目錄)
  - [延伸文件](#延伸文件)
  - [1. 概覽](#1-概覽)
  - [2. 端點](#2-端點)
  - [3. Pod 注入（Annotation / Label）](#3-pod-注入annotation--label)
    - [3.1 Label（Webhook 過濾）](#31-labelwebhook-過濾)
    - [3.2 Annotation（注入設定）](#32-annotation注入設定)
  - [4. 背景同步（Sync Worker）](#4-背景同步sync-worker)
  - [5. 設定（Config）](#5-設定config)
    - [5.1 重要設定摘要](#51-重要設定摘要)
  - [6. Vault 認證](#6-vault-認證)
  - [7. Metrics / Telemetry](#7-metrics--telemetry)
    - [7.1 Metrics](#71-metrics)
    - [7.2 Telemetry（Tracing）](#72-telemetrytracing)
  - [8. 本機開發](#8-本機開發)
    - [8.1 指令](#81-指令)
  - [9. Kubernetes 部署（Kustomize）](#9-kubernetes-部署kustomize)
  - [10. Docker](#10-docker)

## 延伸文件

- 設定：[`docs/config.zh-Hant.md`](config.zh-Hant.md)
- Annotation / Label：[`docs/annotations.zh-Hant.md`](annotations.zh-Hant.md)
- 可觀測性：[`docs/observability.zh-Hant.md`](observability.zh-Hant.md)
- 部署：[`docs/deploy.zh-Hant.md`](deploy.zh-Hant.md)
- Vault Server 設定（K8s Auth/Policy/Role）：[`docs/vault-server-setup.zh-Hant.md`](vault-server-setup.zh-Hant.md)
- AWS Secrets Manager：[`docs/aws-secrets-manager.zh-Hant.md`](aws-secrets-manager.zh-Hant.md)
- **架構圖與流程圖**（Vault 認證與取值）：[`docs/architecture-diagrams.zh-Hant.md`](architecture-diagrams.zh-Hant.md)

---

## 1. 概覽

Vault-Agent 是一個 Kubernetes 同步控制器，提供：

- **Mutating Webhook**：`POST /mutate` 解析 AdmissionReview v1，回傳 JSON Patch 注入 Pod env
- **背景同步 Worker**：定期掃描 Kubernetes Secret 並從 Vault / AWS Secrets Manager 回寫更新
- **可觀測性**：`/metrics`、可選 tracing、結構化日誌（zlogger）
- **外部讀取韌性**：Vault／AWS獨立bulkhead、有界queue、有限retry與in-flight合併

---

## 2. 端點

- **`POST /mutate`**
  - K8s Mutating Webhook endpoint
  - 回傳 JSON Patch（可能為空 `[]`）
  - 會回寫 `X-Request-ID`，並把 request_id 注入到 request context，用於串接日誌
- **`GET /healthz`**：健康檢查（200 = OK）
- **`GET /metrics`**：Prometheus metrics（可開關、可選 Basic Auth）

---

## 3. Pod 注入（Annotation / Label）

Webhook 只會處理符合 `objectSelector` 的 Pod（見 `deployments/kustomize/base/admission.yaml`），並且 **仍需 annotation 明確 opt-in**。

### 3.1 Label（Webhook 過濾）

- `inject-vault-agent: "true"`

### 3.2 Annotation（注入設定）

- `inject-vault-agent: "true"`：啟用注入（必填）
- `inject-vault-agent.backend`：`vault`（預設）或 `aws`
- `inject-vault-agent.path`：Vault path（KV v2 的 path）或 AWS secret name（必填）
- `inject-vault-agent.keys`：JSON array 字串（可選），例如 `["DB_USER","DB_PASS"]`
  - 空/未填：回傳該路徑下所有 key-value

---

## 4. 背景同步（Sync Worker）

當程式能連到 Kubernetes（In-Cluster 或提供 `k8s.kubeconfig`）時：

- 會定期掃描 **帶有 label `inject-vault-agent=true`** 的 Secret
- 依 Secret 的 annotations 解析 backend/path/keys
- 從對應 backend 拉取資料並覆寫 `Secret.Data`
- 僅在有差異時才 Update（避免不必要的 API 呼叫）

> 若你只需要 webhook，可不提供 K8s 連線設定，Sync Worker 會自動停用。

---

## 5. 設定（Config）

設定讀取優先序：**OS Env > `configs/config.yaml` > 預設值**
範例請見 `configs/config.sample.yaml` 與 `configs/.env.example`。

### 5.1 重要設定摘要

- **`app`**：服務名稱、port、env
- **`log`**：由adapter轉成zlogger v1.1.0 `ConfigPatch`，使用strict validation與明確cleanup
- **`vault`**：Vault 地址、KV v2 mount、Token 或 K8s Auth（二擇一）
- **`aws`**：region
- **`k8s.kubeconfig`**：
  - **空字串**：只嘗試 In-Cluster（不會預設讀 `~/.kube/config`）
  - **非空**：使用指定 kubeconfig 路徑
- **`telemetry.enabled`**：tracing 開關
- **`metrics.enabled`** / **`metrics.basic_auth`**：metrics 開關與 Basic Auth
- **`secret_fetch`**：單一總逾時、最大attempts、backoff及每個backend的active／queue容量

---

## 6. Vault 認證

Vault 支援兩種方式（二擇一）：

1. **靜態 Token（本機 / dev）**：設定 `vault.token`
2. **Kubernetes Auth（K8s 部署）**：
   - `vault.auth_k8s_path`：Vault 內 K8s auth mount path（例如 `im-devops-eks`）
   - `vault.auth_k8s_role`：Vault role（例如 `vault-agent`）

Kubernetes Auth啟動登入與後續重新認證都會在該次登入前讀取目前的projected ServiceAccount token，並建立新的`KubernetesAuth`。Secret read回傳403時才會觸發一次重新認證；同一token generation的並行403由單一leader讀取token及登入，其他請求共用結果。系統不使用背景watcher、不提供自訂token path，也不會在讀取或登入失敗時退回舊JWT。靜態Vault token模式不會讀取ServiceAccount token。

---

## 7. Metrics / Telemetry

### 7.1 Metrics

- `metrics.enabled: true` 才會暴露 `/metrics`
- `metrics.basic_auth` 非空（格式 `user:password`）則對 `/metrics` 啟用 Basic Auth

### 7.2 Telemetry（Tracing）

- `telemetry.enabled: true` 才初始化 tracer
- `telemetry.otlp_endpoint`：
  - 空字串：stdout exporter（開發用）
  - 非空：OTLP gRPC exporter

---

## 8. 本機開發

### 8.1 指令

```bash
make run
make test
golangci-lint config verify -c .golangci.yml
make lint
```

Lint使用`.golangci-lint-version`固定的官方binary與repository內`.golangci.yml`。請依[官方安裝文件](https://golangci-lint.run/docs/welcome/install/local/)安裝指定版本；Makefile會在分析前拒絕版本不符的binary。

若`go list ./...`成功但lint在受限環境無法載入packages，請確認`GOCACHE`與`GOLANGCI_LINT_CACHE`指向該環境可寫入的cache目錄。不要在沒有module錯誤證據時執行`go mod tidy`。

> 若要在本機跑 Sync Worker，請提供 `k8s.kubeconfig`；否則只會啟動 HTTP endpoints。

---

## 9. Kubernetes 部署（Kustomize）

baseline manifests 在 `deployments/kustomize/base/`：

```bash
kubectl apply -k deployments/kustomize/base
```

重點：

- Webhook 最終使用 `failurePolicy: Fail`，只對 `inject-vault-agent=true` 的 opt-in Pod fail closed
- Deployment 使用 2 replicas、RollingUpdate 0/1、PDB 1 與 best-effort topology分散
- 首次遷移與緊急rollback使用`overlays/prod-fail-open`，穩定後必須套用正式prod overlay
- `objectSelector` label 過濾 `inject-vault-agent=true`
- Deployment 預設以 non-root（UID/GID 10000）執行

---

## 10. Docker

本專案使用 multi-stage build，並以固定 digest 的 Chainguard 映像降低 CVE 風險，詳見 `Dockerfile`。

## 11. Webhook 安全邊界

Webhook 機密讀取依序執行 caller authentication、AdmissionReview validation 與選配的 workload authorization。`authorization.enabled` 預設為 `true`；policy 可由單一 `policy_file` 或多檔 `policy_dir` 載入。RBAC 僅應透過受管 namespace 的 RoleBinding 授予 Secret `list/update`。

Delivery security gate使用獨立的`vault_agent_admission_security_decisions_total{gate,decision,reason}`觀測caller authentication與Admission contract。Metric固定只有14組series，不包含認證模式、principal、token、certificate、Admission UID、namespace或request body。Caller authentication拒絕不會進入Admission contract；contract拒絕不會進入workload authorization或外部機密fetch。

外部Secret讀取在每個caller完成workload authorization後才進入韌性層。Vault與AWS各自擁有active及queue容量，只對明確暫時性的冪等讀取執行有限retry。相同backend、path與keys只共享進行中的operation；完成後不保存結果cache，後續讀取會重新存取backend，避免延長已撤銷值的生命週期。觀測使用`vault_agent_secret_fetch_requests_total`、`secret_fetch_retries_total`、`secret_fetch_shared_total`、`secret_fetch_inflight`與`secret_fetch_queue_depth`，labels不包含Secret metadata或workload identity。

此metric與`vault_agent_authorization_decisions_total`責任不同：前者表示request是否通過Webhook delivery安全契約，後者表示已驗證workload是否獲准讀取指定backend resource。
