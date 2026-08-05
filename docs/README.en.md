# Vault-Agent Docs (English)

Start here for Vault-Agent setup and operations.
For Traditional Chinese, see [`docs/README.zh-Hant.md`](README.zh-Hant.md).

## Table of Contents

- [Vault-Agent Docs (English)](#vault-agent-docs-english)
  - [Table of Contents](#table-of-contents)
  - [Additional docs](#additional-docs)
  - [1. Overview](#1-overview)
  - [2. Endpoints](#2-endpoints)
  - [3. Pod Injection (Labels / Annotations)](#3-pod-injection-labels--annotations)
    - [3.1 Label (Webhook filter)](#31-label-webhook-filter)
    - [3.2 Annotations (Injection config)](#32-annotations-injection-config)
  - [4. Background Sync (Sync Worker)](#4-background-sync-sync-worker)
  - [5. Configuration](#5-configuration)
  - [6. Vault Authentication](#6-vault-authentication)
  - [7. Metrics / Telemetry](#7-metrics--telemetry)
    - [7.1 Metrics](#71-metrics)
    - [7.2 Telemetry (Tracing)](#72-telemetry-tracing)
  - [8. Local Development](#8-local-development)
  - [9. Kubernetes Deployment (Kustomize)](#9-kubernetes-deployment-kustomize)
  - [10. Docker](#10-docker)

## Additional docs

- Configuration: [`docs/config.en.md`](config.en.md)
- Labels / Annotations: [`docs/annotations.en.md`](annotations.en.md)
- Observability: [`docs/observability.en.md`](observability.en.md)
- Deployment: [`docs/deploy.en.md`](deploy.en.md)
- Vault server setup (K8s Auth/Policy/Role): [`docs/vault-server-setup.en.md`](vault-server-setup.en.md)
- AWS Secrets Manager: [`docs/aws-secrets-manager.en.md`](aws-secrets-manager.en.md)
- **Architecture & flow diagrams** (Vault auth & fetch): [`docs/architecture-diagrams.en.md`](architecture-diagrams.en.md)

---

## 1. Overview

Vault-Agent is a Kubernetes controller that provides:

- A **mutating webhook** (`POST /mutate`) that returns JSON Patch to inject Pod env
- A **background sync worker** to reconcile Kubernetes Secrets from Vault / AWS Secrets Manager
- Observability via **Prometheus metrics**, optional **OTLP tracing**, and structured logs (zlogger)

Pod webhook injection and background Secret sync are separate integration modes. Webhook injection writes container environment variables and requires Pod labels, Pod annotations, and caller authentication. Secret sync updates Kubernetes `Secret.Data` and requires Secret labels and annotations, `K8S_NAMESPACE`, a RoleBinding, and `sync_rules`. Use Secret sync for configuration files mounted through a volume. See [`docs/annotations.en.md`](annotations.en.md).

---

## 2. Endpoints

- **`POST /mutate`**
  - Kubernetes mutating webhook endpoint (AdmissionReview v1)
  - Returns JSON Patch (may be empty `[]`)
  - Adds `X-Request-ID` header and injects request_id into context for log correlation
- **`GET /healthz`**: health probe (200 = OK)
- **`GET /readyz`**: readiness probe (`503` during startup and shutdown, `200` after both listeners bind)
- **`GET /metrics`**: Prometheus metrics (toggleable, optional Basic Auth)

---

## 3. Pod Injection (Labels / Annotations)

The webhook only processes Pods matched by `objectSelector` (see `deployments/kustomize/base/admission.yaml`), and it also requires explicit opt-in via annotations.

### 3.1 Label (Webhook filter)

- `inject-vault-agent: "true"`

### 3.2 Annotations (Injection config)

- `inject-vault-agent: "true"`: enable injection (required)
- `inject-vault-agent.backend`: `vault` (default) or `aws`
- `inject-vault-agent.path`: Vault KV v2 path or AWS secret name (required)
- `inject-vault-agent.keys`: JSON array string (optional), e.g. `["DB_USER","DB_PASS"]`
  - empty / omitted: return all key-value pairs from the secret

---

## 4. Background Sync (Sync Worker)

When Vault-Agent can connect to Kubernetes, either in-cluster or through `k8s.kubeconfig`, it will:

- periodically list Secrets labeled with `inject-vault-agent=true`
- parse backend/path/keys from Secret annotations
- fetch data from the backend and update `Secret.Data`
- only call Update when data differs

If you only need the webhook, you can run without Kubernetes connectivity and the sync worker will be disabled automatically.

---

## 5. Configuration

Load order: **OS env > `configs/config.yaml` > defaults**
See `configs/config.sample.yaml` and `configs/.env.example`.

Key points:

- **`k8s.kubeconfig`**:
  - empty: in-cluster only (**no implicit `~/.kube/config`**)
  - non-empty: use the given kubeconfig path
- **`log`** is converted to the zlogger v1.1.0 `ConfigPatch` contract. Invalid levels, formats, outputs, or file names stop startup
- **`metrics.enabled`** and `metrics.basic_auth` control `/metrics`
- **`telemetry.enabled`** and `telemetry.otlp_endpoint` control tracing
- **`authorization`** controls workload policy, file or directory loading, hot reload, and optional audit fields
- **`secret_fetch`** sets one total timeout and separate Vault/AWS concurrency and queue limits

---

## 6. Vault Authentication

Choose one of:

1. **Static token** (local/dev): `vault.token`
2. **Kubernetes auth** (in cluster):
   - `vault.auth_k8s_path` (e.g. `im-devops-eks`)
   - `vault.auth_k8s_role` (e.g. `vault-agent`)

Kubernetes authentication reads the current projected ServiceAccount token for the initial login and for each real re-authentication. A Vault Secret read that returns `403` can trigger one re-authentication and one verification read. Concurrent `403` responses from the same token generation share that login result.

---

## 7. Metrics / Telemetry

### 7.1 Metrics

- `/metrics` is exposed only when `metrics.enabled: true`
- if `metrics.basic_auth` is non-empty (`user:password`), `/metrics` requires HTTP Basic Auth

### 7.2 Telemetry (Tracing)

- tracer initializes only when `telemetry.enabled: true`
- `telemetry.otlp_endpoint`:
  - empty: stdout exporter
  - non-empty: OTLP over gRPC or HTTP, selected by `telemetry.otlp_transport`

---

## 8. Local Development

```bash
make run
make test
golangci-lint config verify -c .golangci.yml
make lint
```

Lint uses the official binary version pinned by `.golangci-lint-version` and the repository-owned `.golangci.yml`. Install that version by following the [official installation guide](https://golangci-lint.run/docs/welcome/install/local/). The Makefile rejects a mismatched binary before analysis.

If `go list ./...` succeeds but lint cannot load packages in a restricted environment, point `GOCACHE` and `GOLANGCI_LINT_CACHE` to cache directories writable by that environment. Do not run `go mod tidy` without evidence of a module error.

To enable the sync worker locally, provide `k8s.kubeconfig`. Without it, only HTTP endpoints will run.

The test suite includes race tests. Run coverage with `make cover` or write a profile with `make cover-html`. The `main` branch measured 85.16% statement coverage on 2026-08-05. Treat that number as a dated baseline rather than a permanent badge.

---

## 9. Kubernetes Deployment (Kustomize)

Baseline manifests live in `deployments/kustomize/base/`:

```bash
kubectl apply -k deployments/kustomize/base
```

Notes:

- final webhook state uses `failurePolicy: Fail` only for Pods labeled `inject-vault-agent=true`
- the Deployment uses two replicas, RollingUpdate 0/1, PDB 1, and best-effort topology distribution
- initial migration and emergency rollback use `overlays/prod-fail-open`. Return to the prod overlay after recovery
- `objectSelector` filters Pods by `inject-vault-agent=true`
- runs as non-root by default (UID/GID 10000)

---

## 10. Docker

Multi-stage build with pinned Chainguard image digests. See `Dockerfile`.

## 11. Secret access boundary

Webhook requests pass through caller authentication, AdmissionReview validation, and workload authorization before any Vault or AWS call. Authorization is enabled by default. Policies can come from one YAML file or a directory mounted at `/app/policy`.

Delivery failures and workload authorization use different metrics. `vault_agent_admission_security_decisions_total` records authentication and contract results with 14 fixed series. `vault_agent_authorization_decisions_total` records the policy decision. Neither metric includes a secret path, key, token, certificate, Admission UID, or request body.

Vault and AWS have separate active and queue limits. Identical in-flight reads share one backend operation, but completed values and errors are never cached.
