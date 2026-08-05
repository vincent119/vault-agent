# Vault-Agent Configuration Reference

This document covers configuration sources, service endpoints, external secret backends, fetch resilience, access control, and the policy lifecycle. Working examples are available at:

- [`configs/config.sample.yaml`](../configs/config.sample.yaml)
- [`configs/.env.example`](../configs/.env.example)
- [`configs/policy.sample.yaml`](../configs/policy.sample.yaml)
- [`configs/policies/`](../configs/policies/)

## 1. Configuration loading

### 1.1 Precedence

When the same field appears in more than one source, Vault-Agent uses this order:

1. OS environment variables
2. `configs/config.yaml`
3. Application defaults

### 1.2 Listeners and `app.port`

Vault-Agent binds two listeners. `app.port` remains as compatibility metadata and a log field. It does not bind a network port.

| Purpose | Setting | Default | Protocol |
| --- | --- | --- | --- |
| Admission webhook | `webhook.port` | `8443` | HTTPS |
| Health, readiness, and metrics | `operations.port` | `8081` | HTTP |
| Compatibility metadata | `app.port` | `8080` | No listener |

## 2. Application and logging

### 2.1 `app`

| Field | Description |
| --- | --- |
| `app.name` | Service name and telemetry service name |
| `app.env` | Runtime environment, such as `dev` or `prod` |
| `app.port` | Compatibility metadata currently written only to logs |

### 2.2 `log`

Vault-Agent converts `LogConfig` into the zlogger v1.1.0 `ConfigPatch` contract, then passes it to zlogger for normalization and validation.

| Field | Accepted values and behavior |
| --- | --- |
| `log.level` | `debug`, `info`, `warn`, `error`, or `fatal` |
| `log.format` | `console` or `json` |
| `log.outputs` | `console`, `file`, or both. At least one unique output is required |
| `log.log_path` | Base directory for file output. Default: `./logs` |
| `log.file_name` | Safe leaf name. An empty value selects a date-based name |
| `log.add_caller` | Include caller information |
| `log.add_stacktrace` | Include stack traces |
| `log.development` | Enable development mode |
| `log.color_enabled` | Enable console colors |

`log.file_name` rejects path separators, NUL, absolute paths, and Windows drive prefixes. Unknown levels, formats, outputs, duplicate outputs, and unsafe file names stop startup.

When `app.env=prod`, Vault-Agent forces these values:

- `format=json`
- `development=false`
- `color_enabled=false`

JSON output contains no ANSI color codes. New log directories use mode `0700`, and new files use `0600`. Existing permissions remain unchanged. An explicit Boolean `false` is preserved.

## 3. External secret backends

### 3.1 `vault`

Vault uses KV v2. Configure one authentication mode:

| Mode | Required fields | Intended use |
| --- | --- | --- |
| Static token | `vault.address`, `vault.token`, `vault.mount_path` | Local or test environments |
| Kubernetes auth | `vault.address`, `vault.auth_k8s_path`, `vault.auth_k8s_role`, `vault.mount_path` | Kubernetes workloads |

Field details:

- `vault.address`: Vault URL
- `vault.mount_path`: KV v2 mount. Default: `secret`
- `vault.token`: static Vault token
- `vault.auth_k8s_path`: Vault Kubernetes auth mount path, such as `devops-eks`
- `vault.auth_k8s_role`: Vault role, such as `vault-agent`

Kubernetes auth reads the projected ServiceAccount token during initial login. When a Vault secret read returns `403`, Vault-Agent coordinates one reauthentication, rereads the current token file, and performs one verification read.

### 3.2 `aws`

| Field | Description |
| --- | --- |
| `aws.region` | AWS region containing the Secrets Manager secret |

The AWS SDK uses its default credential chain. EKS should provide Pod-scoped permissions through EKS Pod Identity or IRSA.

## 4. Kubernetes and background sync

### 4.1 `k8s`

| Field state | Behavior |
| --- | --- |
| Empty `k8s.kubeconfig` | Try in-cluster config only. Vault-Agent does not read `~/.kube/config` |
| Non-empty `k8s.kubeconfig` | Use the specified kubeconfig file |
| Empty `k8s.namespace` | Scan every namespace visible through the current RBAC permissions |
| Non-empty `k8s.namespace` | Scan only the specified namespace |

The Kustomize base enables single-namespace mode with `K8S_NAMESPACE=vault-agent`. A RoleBinding in that namespace grants Secret `get`, `list`, and `update`. Do not leave this value empty when Vault-Agent has only a namespace-scoped RoleBinding.

### 4.2 `sync`

| Field | Default | Description |
| --- | --- | --- |
| `sync.interval_seconds` | `60` | Sync Worker scan interval in seconds |

When no Kubernetes client is available, the Sync Worker does not start. The webhook and operations endpoints can still run.

## 5. External secret fetch resilience

`secret_fetch` controls the total time, retries, active operations, and queue for Vault and AWS reads. Each backend receives its own limits.

| Field | Environment variable | Default | Description |
| --- | --- | --- | --- |
| `secret_fetch.timeout_seconds` | `SECRET_FETCH_TIMEOUT_SECONDS` | `4` | Complete budget for one logical fetch |
| `secret_fetch.max_attempts` | `SECRET_FETCH_MAX_ATTEMPTS` | `3` | General adapter attempts, including the first read |
| `secret_fetch.initial_backoff_milliseconds` | `SECRET_FETCH_INITIAL_BACKOFF_MILLISECONDS` | `100` | Ceiling for the first retry backoff |
| `secret_fetch.max_backoff_milliseconds` | `SECRET_FETCH_MAX_BACKOFF_MILLISECONDS` | `800` | Exponential backoff ceiling |
| `secret_fetch.max_concurrent_requests` | `SECRET_FETCH_MAX_CONCURRENT_REQUESTS` | `16` | Active operation limit per backend |
| `secret_fetch.max_queued_requests` | `SECRET_FETCH_MAX_QUEUED_REQUESTS` | `32` | Queue limit per backend. A value of `0` rejects when active capacity is full |

The complete timeout includes queue wait, retry backoff, Vault Kubernetes reauthentication, and every attempt. Timeout, attempts, backoff, and concurrency must be greater than `0`. Queue size cannot be negative, and maximum backoff cannot be lower than initial backoff.

### 5.1 Retries and shared reads

- The Vault and AWS SDKs each use one internal attempt. The resilient fetcher controls general retries.
- Only classified transient read failures are retried.
- Not-found results, authentication or authorization failures, invalid responses, and context cancellation are terminal.
- Requests with the same backend, path, and canonical keys share only an active operation.
- Completed operations are removed immediately. Successful values and errors are not cached.
- A Vault Kubernetes auth `403` recovery can add one secret verification read, so the Vault secret read limit is `max_attempts + 1`.

## 6. Webhook security

The webhook path performs caller authentication, AdmissionReview contract validation, and workload authorization before reading an external secret.

### 6.1 TLS and caller authentication

| Field | Description |
| --- | --- |
| `tls.cert_file` | Webhook TLS certificate |
| `tls.key_file` | Webhook TLS private key |
| `webhook.auth_mode` | `mtls`, `bearer`, or `disabled`. Production rejects `disabled` |
| `webhook.client_ca_file` | mTLS client CA file |
| `webhook.allowed_principals` | Caller principals allowed by mTLS |
| `webhook.bearer_token_file` | Bearer token file. Token literals are not accepted |

`webhook.auth_mode` is a string enum, not a Boolean. YAML and environment variables must use `"mtls"`, `"bearer"`, or `"disabled"`. Values such as `true`, `false`, `"true"`, and `"false"` are invalid and cause startup validation to report `unsupported webhook.auth_mode`.

The application default is `disabled`, while the Kubernetes base and production manifests override it with `WEBHOOK_AUTH_MODE=bearer`. Production rejects `disabled`. Bearer mode also requires `webhook.bearer_token_file` to reference an existing readable file whose content matches the bearer token sent by the API Server when it calls the webhook.

```yaml
webhook:
  auth_mode: "bearer"
  bearer_token_file: /etc/vault-agent/webhook-auth/token
```

### 6.2 Workload authorization

| Field | Default | Description |
| --- | --- | --- |
| `authorization.enabled` | `true` | Enforce workload policy |
| `authorization.policy_file` | Empty | One policy YAML file |
| `authorization.policy_dir` | Empty | Directory containing multiple policy YAML files |
| `authorization.reload_interval_seconds` | `30` | Policy polling interval. A value of `0` loads only during startup |
| `authorization.audit.enabled` | `false` | Write structured authorization audit logs |
| `authorization.audit.include_identity` | `false` | Add namespace and an available ServiceAccount |

`policy_file` and `policy_dir` are mutually exclusive. The Kubernetes manifests mount a ConfigMap at `/app/policy` and set `AUTHORIZATION_POLICY_DIR=/app/policy`. Each `.yaml` or `.yml` file in that directory is loaded as a separate policy file.

When `authorization.enabled=true`, one policy source is required. Startup validation fails when both sources are empty or both are configured.

Disabling workload authorization bypasses only namespace, ServiceAccount, backend, path, and key policy checks. Caller authentication, AdmissionReview validation, Vault or AWS backend policy, and Kubernetes RBAC remain active.

## 7. Policy loading and reload

### 7.1 Publication rules

Each Pod reads and validates a complete candidate independently. Vault-Agent atomically publishes a new process-local generation only when the source remains stable during the read and every rule is valid. The webhook and Sync Worker share that generation.

The last-known-good policy remains active, and readiness stays unchanged, in these cases:

- Invalid YAML or rule semantics
- A source changing during the read
- A policy directory with no YAML files
- A file read failure

ConfigMap propagation and polling can leave replicas on different generations for a short period. `reload_interval_seconds` is a polling interval, not the maximum convergence time for the Deployment.

### 7.2 Revoke all access

To revoke every permission, deploy a valid policy with empty rule sets:

```yaml
version: v1
webhook_rules: []
sync_rules: []
```

Deleting every policy file creates an empty directory. Vault-Agent treats that state as a reload failure and continues using the last-known-good policy, so file deletion does not revoke existing access.

### 7.3 Policy metrics

| Metric | Purpose |
| --- | --- |
| `vault_agent_authorization_enforcement_enabled` | Whether authorization enforcement is active |
| `vault_agent_policy_generation` | Process-local generation published by this Pod |
| `vault_agent_policy_reload_total{result="success|unchanged|failure"}` | Policy reload results |
| `vault_agent_policy_last_reload_success_unixtime` | Unix time of the latest successful publication |

`vault_agent_policy_generation` is not a cross-Pod policy identity. Check reload failures and the latest success time when assessing replica convergence.

## 8. Metrics, tracing, and audit

### 8.1 `metrics`

| Field | Description |
| --- | --- |
| `metrics.enabled` | Serve `/metrics` |
| `metrics.basic_auth` | `user:password`. A non-empty value enables HTTP Basic Auth |

Authorization decisions are recorded in `vault_agent_authorization_decisions_total{surface,decision,reason,backend}`. Its fixed taxonomy creates 24 series and excludes namespace, ServiceAccount, path, keys, RuleID, resource name, UID, and error text.

### 8.2 `telemetry`

| Field | Description |
| --- | --- |
| `telemetry.enabled` | Enable tracing |
| `telemetry.otlp_endpoint` | Use stdout when empty and an OTLP exporter when non-empty |
| `telemetry.otlp_transport` | `grpc` or `http`. Default: `grpc` |
| `telemetry.otlp_compression` | `none` or `gzip` |
| `telemetry.otlp_headers` | Comma-separated `key=value` headers |
| `telemetry.otlp_basic_auth` | OTLP Basic Auth in `user:password` format |

gRPC commonly uses port `4317`, and HTTP commonly uses port `4318`. Both transports support OTLP Basic Auth.

### 8.3 Authorization audit

With audit enabled and `include_identity=false`, logs contain only `surface`, `decision`, `reason`, and `backend`. Enabling identity allows the webhook to add namespace and ServiceAccount. Sync can add namespace only.

No audit mode writes secret paths, keys, RuleID values, policy fingerprints, credentials, or raw backend errors. Configure retention, capacity, and minimum read permissions for centralized logs before enabling identity audit.

## 9. Pre-deployment validation

Use the same Vault-Agent binary to validate one file or a complete directory:

```bash
vault-agent policy validate --file configs/policy.sample.yaml
vault-agent policy validate --dir configs/policies
```

This command does not load application configuration or initialize Vault, AWS, or Kubernetes clients.

| Exit code | Meaning |
| --- | --- |
| `0` | Valid policy |
| `1` | Policy format or semantic error |
| `2` | Invalid command or flags |

Errors contain only the file name, rule location, rule ID, and error type. They do not print path prefixes, templates, keys, or the complete YAML document.
