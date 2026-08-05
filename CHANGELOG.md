# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project aims to follow [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## Unreleased

## 0.2.0 - 2026-08-05

### Breaking Changes

- Workload authorization is enabled by default. Startup now requires a valid source in either `authorization.policy_file` or `authorization.policy_dir`, and the two sources are mutually exclusive.
- Production rejects `webhook.auth_mode=disabled`. Deployments must configure mTLS or bearer caller authentication.
- The production webhook now uses `failurePolicy: Fail`. For the first upgrade, apply the `prod-fail-open` overlay, verify two ready endpoints, and then switch to the production overlay.
- After a successful remote fetch, the Sync Worker replaces the complete `Secret.Data` snapshot. Keys removed remotely and extra manually managed keys in a synchronized Secret are deleted.

### Security

- Added caller authentication, AdmissionReview contract validation, and workload authorization gates before external secret reads.
- Added workload policies that authorize webhook and background sync access by namespace, ServiceAccount, backend, path, and keys.
- Restricted bearer authentication to token files so credential literals do not enter environment variables or configuration files.
- Added fixed, low-cardinality admission and authorization decision metrics, plus opt-in security audit logs.

### Added

- Added single-file and `/app/policy` directory policy loading, the `policy validate` command, and a CI validation gate.
- Added policy hot reload, last-known-good retention, valid empty-rule revocation, and process-local generation metrics.
- Added a complete timeout budget, bounded retries, per-backend concurrency and queues, and shared identical in-flight reads for external secret fetches.
- Added `/readyz`, two-replica rolling updates, a PodDisruptionBudget, topology spreading, and a fail-open migration overlay for the webhook.
- Added OTLP gRPC and HTTP transports, compression, custom headers, and Basic Auth to the OpenTelemetry exporter.

### Changed

- Updated the Go toolchain to `1.26.5` and zlogger to `v1.1.0` with its strict `ConfigPatch` contract.
- Pinned the golangci-lint version and repository configuration so `make lint` produces reproducible results.
- Updated Kubernetes termination to use native `preStop.sleep`, readiness withdrawal, and a shared cleanup budget.
- Synchronized the public English and Traditional Chinese documentation with the current configuration, security boundaries, Vault and AWS authentication, and operating procedures.

### Fixed

- Fixed secret deletion, empty snapshot, and full-snapshot revocation semantics while preserving existing data after fetch failures.
- Added bounded retries for Kubernetes Secret update conflicts so newer resource versions are not overwritten.
- Fixed Sync Worker shutdown so it stops further scans and cancels active fetches, queue waits, and retry backoff.
- Fixed Vault Kubernetes auth recovery after `403` responses by rereading the projected ServiceAccount token and coordinating concurrent reauthentication through one leader.
- Fixed webhook readiness so it becomes ready only after the TLS key pair and both listeners are available, and partially acquired listeners are closed after startup failure.
- Fixed multi-architecture Docker builds so amd64 and arm64 images contain binaries built for their target platforms.

## 0.1.0 - 2026-03-12

### Added

- DDD-style structure with webhook delivery, application use-cases, domain abstractions, and infra implementations.
- Mutating webhook `POST /mutate` with opt-in annotations and label-based filtering.
- Background sync worker to reconcile Kubernetes Secrets from Vault/AWS (enabled only when Kubernetes config is available).
- Vault KV v2 secret fetcher with optional Kubernetes Auth login.
- AWS Secrets Manager secret fetcher (JSON parsing with fallback to raw string).
- Observability:
  - Prometheus metrics with enable/disable switch and optional Basic Auth for `/metrics`
  - OpenTelemetry tracing with enable/disable switch and OTLP/stdout exporters
  - Structured logging via `zlogger` with request_id correlation
- Docker multi-stage build with pinned image digests. The container runs as non-root (UID/GID 10000) with timezone set.
- Formal documentation split into Traditional Chinese and English under `docs/`.
