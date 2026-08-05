# Vault-Agent

> Kubernetes 密鑰同步控制器 · A Kubernetes Secret Sync Controller

[![GitHub](https://img.shields.io/badge/github-vincent119%2Fvault--agent-blue?logo=github)](https://github.com/vincent119/vault-agent)
![Go](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white)
![License](https://img.shields.io/badge/License-MIT-blue)
![Architecture](https://img.shields.io/badge/Architecture-DDD%20%2B%20Clean-lightgrey)
![GitHub Release](https://img.shields.io/github/v/tag/vincent119/vault-agent?label=release)

---

## 概覽 | Overview

Vault-Agent 是以 **Go** 撰寫的 Kubernetes 機密注入與同步服務。Pod 建立時，Mutating Webhook 依 annotation 讀取 Vault 或 AWS Secrets Manager，並回傳 JSON Patch。背景 Worker 則把遠端資料的完整快照寫回 Kubernetes Secret。

Webhook 的外部讀取依序通過 caller authentication、AdmissionReview contract validation 與 workload authorization。背景同步也會套用 workload authorization。專案採 DDD 與 Clean Architecture 分層，依賴在 `main.go` 手動組裝，HTTP server 使用標準函式庫 `net/http`。

Vault-Agent is a Go service for injecting and syncing Kubernetes secrets. The admission webhook reads Vault or AWS Secrets Manager only after caller authentication, AdmissionReview validation, and workload authorization. A background worker can also replace managed Kubernetes Secret data with the latest remote snapshot.

---

## 主要功能 | Key Features

| 功能 | 說明 |
| ------ | ------ |
| **Mutating Webhook** | `POST /mutate`：解析 AdmissionReview，回傳 JSON Patch 將機密注入 Pod 環境變數 |
| **背景同步 Worker** | 定期掃描帶有標籤的 Kubernetes Secret，主動從遠端後端覆寫更新，確保資料一致 |
| **多機密後端** | 同時支援 **HashiCorp Vault**（KV v2，Token / K8s Auth）與 **AWS Secrets Manager** |
| **可觀測性** | Prometheus `/metrics`、可選 OTLP gRPC Tracing、結構化日誌（zlogger） |
| **啟動就緒** | `/readyz` 初始回傳 `503`。TLS key pair 有效且兩個 listeners 都成功 bind 後才回傳 `200` |
| **優雅關機** | Kubernetes 使用 5 秒 native preStop 與 45 秒 termination budget。收到 `SIGINT` 或 `SIGTERM` 後，程式先撤下 readiness，再取消外部讀取並清理服務 |
| **安全執行** | 以 non-root（UID/GID 10000）執行。Webhook 只攔截 opt-in Pod，正式 overlay 使用 2 replicas 與 `failurePolicy: Fail` |

---

## 架構 | Architecture

採 DDD 標準分層，依賴在 `cmd/vault-agent/main.go` 手動組裝：

```bash
vault-agent/
├── cmd/vault-agent/main.go        # 進入點：手動組裝各層、啟動 Server
├── internal/
│   ├── configs/                   # 設定載入（viper，支援 OS Env > config.yaml > 預設值）
│   ├── syncer/
│   │   ├── domain/                # 領域層：SecretFetcher 介面、SecretRef、Domain Errors
│   │   ├── application/           # 應用層：MutateUseCase、SyncWorkerUseCase
│   │   ├── infra/                 # 實作層：Vault Client、AWS Client、K8s Repository
│   │   └── delivery/              # 介面層：Webhook HTTP Handler
│   └── infra/
│       ├── logger/                # zlogger 封裝
│       ├── telemetry/             # OTLP Tracing
│       └── metrics/               # Prometheus 指標
├── deployments/kustomize/         # Kubernetes manifests（base + overlays）
├── configs/config.sample.yaml     # 設定檔範例
└── Dockerfile                     # Multi-stage build（Chainguard distroless）
```

**HTTP 端點：**

| 端點 | 說明 |
| ------ | ------ |
| `POST /mutate` | Kubernetes Mutating Webhook |
| `GET /healthz` | Liveness Probe |
| `GET /readyz` | 啟動就緒狀態 / Readiness Probe |
| `GET /metrics` | Prometheus metrics（可加 Basic Auth） |

---

## 快速開始 | Quick Start

**本機執行：**

```bash
cp configs/config.sample.yaml configs/config.yaml
# 編輯 config.yaml 填入 Vault / AWS 設定
make run
```

**執行測試：**

```bash
make test
```

**執行 lint：**

先依[官方安裝文件](https://golangci-lint.run/docs/welcome/install/local/)安裝 `.golangci-lint-version` 指定的 binary 版本。Makefile 會拒絕其他版本。

```bash
golangci-lint config verify -c .golangci.yml
make lint
```

若`go list ./...`成功但lint在受限環境無法載入packages，請確認`GOCACHE`與`GOLANGCI_LINT_CACHE`指向該環境可寫入的cache目錄。不得直接以`go mod tidy`取代診斷。

**部署至 Kubernetes：**

```bash
kubectl apply -k deployments/kustomize/base
```

> 若要啟用背景同步 Worker，需提供 `k8s.kubeconfig`（或以 In-Cluster 方式執行）。否則僅啟動 HTTP 端點。
>
> 背景同步遇到短暫的 Kubernetes update conflict 時會執行 bounded retry，且不會重複讀取外部機密。若同步 opt-in 或 backend/path/keys 在 conflict 期間改變，本輪會停止寫入並由下一輪重新驗證授權與讀取資料。

---

## 文件 | Documentation

| 語言    | 入口   |
|--------|-------|
| 繁體中文 | [`docs/README.zh-Hant.md`](docs/README.zh-Hant.md) |
| English | [`docs/README.en.md`](docs/README.en.md) |

詳細文件：

- [設定說明](docs/config.zh-Hant.md) / [Configuration](docs/config.en.md)
- [Annotation / Label 規範](docs/annotations.zh-Hant.md) / [Annotations](docs/annotations.en.md)
- [可觀測性](docs/observability.zh-Hant.md) / [Observability](docs/observability.en.md)
- [部署指南](docs/deploy.zh-Hant.md) / [Deployment](docs/deploy.en.md)
- [Vault Server 設定](docs/vault-server-setup.zh-Hant.md) / [Vault Server Setup](docs/vault-server-setup.en.md)
- [AWS Secrets Manager](docs/aws-secrets-manager.zh-hant.md) / [AWS Secrets Manager](docs/aws-secrets-manager.en.md)
- [架構圖](docs/architecture-diagrams.zh-Hant.md) / [Architecture Diagrams](docs/architecture-diagrams.en.md)
