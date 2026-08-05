# Vault-Agent 文件（繁體中文）

從這裡開始設定與維運 Vault-Agent。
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
- AWS Secrets Manager：[`docs/aws-secrets-manager.zh-hant.md`](aws-secrets-manager.zh-hant.md)
- **架構圖與流程圖**（Vault 認證與取值）：[`docs/architecture-diagrams.zh-Hant.md`](architecture-diagrams.zh-Hant.md)

---

## 1. 概覽

Vault-Agent 是一個 Kubernetes 同步控制器，提供：

- **Mutating Webhook**：`POST /mutate` 解析 AdmissionReview v1，回傳 JSON Patch 注入 Pod env
- **背景同步 Worker**：定期掃描 Kubernetes Secret 並從 Vault / AWS Secrets Manager 回寫更新
- **可觀測性**：`/metrics`、可選 tracing、結構化日誌（zlogger）
- **外部讀取韌性**：Vault／AWS獨立bulkhead、有界queue、有限retry與in-flight合併

Pod Webhook 注入與 Secret 背景同步是兩種不同的介接方式。前者將機密注入 container env，需要 Pod label、Pod annotations 與 caller authentication；後者更新 Kubernetes `Secret.Data`，需要 Secret label/annotations、`K8S_NAMESPACE`、RoleBinding 與 `sync_rules`。使用 volume 掛載 config file 時應選擇 Secret 背景同步，詳見 [`docs/annotations.zh-Hant.md`](annotations.zh-Hant.md)。

---

## 2. 端點

- **`POST /mutate`**
  - K8s Mutating Webhook endpoint
  - 回傳 JSON Patch（可能為空 `[]`）
  - 會回寫 `X-Request-ID`，並把 request_id 注入到 request context，用於串接日誌
- **`GET /healthz`**：健康檢查（200 = OK）
- **`GET /readyz`**：就緒檢查。啟動與關機期間回傳 `503`，兩個 listeners bind 完成後回傳 `200`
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

只需要 Webhook 時可以不提供 K8s 連線設定，Sync Worker 會自動停用。

---

## 5. 設定（Config）

設定讀取優先序：**OS Env > `configs/config.yaml` > 預設值**
範例請見 `configs/config.sample.yaml` 與 `configs/.env.example`。

### 5.1 重要設定摘要

- **`app`**：服務名稱、port、env
- **`log`**：轉成 zlogger v1.1.0 `ConfigPatch`。無效 level、format、output 或 file name 會中止啟動
- **`vault`**：Vault 地址、KV v2 mount、Token 或 K8s Auth（二擇一）
- **`aws`**：region
- **`k8s.kubeconfig`**：
  - **空字串**：只嘗試 In-Cluster（不會預設讀 `~/.kube/config`）
  - **非空**：使用指定 kubeconfig 路徑
- **`telemetry.enabled`**：tracing 開關
- **`metrics.enabled`** / **`metrics.basic_auth`**：metrics 開關與 Basic Auth
- **`authorization`**：workload policy、單檔或目錄來源、hot reload 與選配 audit
- **`secret_fetch`**：單一總逾時、最大 attempts、backoff，以及每個 backend 的 active／queue 容量

---

## 6. Vault 認證

Vault 支援兩種方式（二擇一）：

1. **靜態 Token（本機 / dev）**：設定 `vault.token`
2. **Kubernetes Auth（K8s 部署）**：
   - `vault.auth_k8s_path`：Vault 內 K8s auth mount path（例如 `im-devops-eks`）
   - `vault.auth_k8s_role`：Vault role（例如 `vault-agent`）

Kubernetes Auth 在初次登入及每次實際重新認證前，都會讀取目前的 projected ServiceAccount token。Vault Secret read 回傳 `403` 時，單一 logical fetch 最多重新認證一次並驗證重讀一次。同一 token generation 的並行 `403` 共用一個登入結果。程式不使用背景 watcher，也不會在讀檔或登入失敗後退回舊 JWT。

---

## 7. Metrics / Telemetry

### 7.1 Metrics

- `metrics.enabled: true` 才會暴露 `/metrics`
- `metrics.basic_auth` 非空（格式 `user:password`）則對 `/metrics` 啟用 Basic Auth

### 7.2 Telemetry（Tracing）

- `telemetry.enabled: true` 才初始化 tracer
- `telemetry.otlp_endpoint`：
  - 空字串：stdout exporter（開發用）
  - 非空：依 `telemetry.otlp_transport` 使用 OTLP gRPC 或 HTTP exporter

---

## 8. 本機開發

### 8.1 指令

```bash
make run
make test
golangci-lint config verify -c .golangci.yml
make lint
```

Lint 使用 `.golangci-lint-version` 固定官方 binary 版本，並讀取 repository 內的 `.golangci.yml`。請依[官方安裝文件](https://golangci-lint.run/docs/welcome/install/local/)安裝指定版本。Makefile 會在分析前拒絕版本不符的 binary。

若`go list ./...`成功但lint在受限環境無法載入packages，請確認`GOCACHE`與`GOLANGCI_LINT_CACHE`指向該環境可寫入的cache目錄。不要在沒有module錯誤證據時執行`go mod tidy`。

測試預設包含 race detector。使用 `make cover` 查看 package coverage，或用 `make cover-html` 產生 profile。`main` 在 2026-08-05 的 statement coverage 為 85.16%，這是有日期的基準值，不是固定 badge。

> 若要在本機跑 Sync Worker，請提供 `k8s.kubeconfig`。否則只會啟動 HTTP endpoints。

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

Webhook 機密讀取依序執行 caller authentication、AdmissionReview validation 與 workload authorization。`authorization.enabled` 預設為 `true`，policy 可由單一 `policy_file` 或多檔 `policy_dir` 載入。Sync Worker 的 `K8S_NAMESPACE` 必須對應同一 namespace 的 RoleBinding，並只授予 Secret `get/list/update`。

Delivery security gate 使用獨立的 `vault_agent_admission_security_decisions_total{gate,decision,reason}` 觀測 caller authentication 與 Admission contract。Metric 固定只有 14 組 series，不包含認證模式、principal、token、certificate、Admission UID、namespace 或 request body。Caller authentication 拒絕後不會進入 Admission contract。Contract 拒絕後也不會進入 workload authorization 或外部機密 fetch。

每個 caller 通過 workload authorization 後，外部 Secret 讀取才會進入韌性層。Vault 與 AWS 各有自己的 active 與 queue 容量，只有明確分類為暫時性的冪等讀取會重試。相同 backend、path 與 keys 只共享進行中的 operation。完成後不保留 result cache，後續請求仍會讀取 backend，避免延長已撤銷值的生命週期。相關 metrics 不包含 Secret metadata 或 workload identity。

兩組 metrics 的責任不同。`vault_agent_admission_security_decisions_total` 表示 request 是否通過 Webhook delivery 安全契約。`vault_agent_authorization_decisions_total` 表示已驗證的 workload 是否獲准讀取指定 backend resource。
