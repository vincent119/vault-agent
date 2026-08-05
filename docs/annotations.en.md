# Labels / Annotations (English)

This document describes the labels and annotations used by Vault-Agent for Pod injection and Secret sync.

## 1. Webhook filtering

### 1.1 Namespace label (required)

The mutating webhook uses `MutatingWebhookConfiguration.namespaceSelector` and only processes Pods in namespaces labeled with:

- `vault-agent.io/admission-webhooks: "enabled"`

Without this label on the namespace, the API Server will never forward requests to vault-agent regardless of what is set on individual Pods.

```bash
kubectl label namespace <your-namespace> vault-agent.io/admission-webhooks=enabled
```

Or manage it via a `namespace.yaml` in GitOps:

```yaml
apiVersion: v1
kind: Namespace
metadata:
  name: <your-namespace>
  labels:
    vault-agent.io/admission-webhooks: "enabled"
```

### 1.2 Pod label (required)

The mutating webhook also uses `MutatingWebhookConfiguration.objectSelector` and only processes Pods with:

- `inject-vault-agent: "true"`

Definition: `deployments/kustomize/base/admission.yaml`.

> **Important**: Place this label under **`spec.template.metadata.labels`** in the Pod template. The webhook's `objectSelector` matches the Pod object, and Deployment labels are not inherited by Pods.

```yaml
spec:
  template:
    metadata:
      labels:
        app: myapp
        inject-vault-agent: "true"  # ← correct location
```

## 2. Pod injection (Pod annotations)

### 2.1 Enable injection

- `inject-vault-agent: "true"` (required)

### 2.2 Backend / path / keys

- `inject-vault-agent.backend`: `vault` (default) or `aws`
- `inject-vault-agent.path`: secret path (required)
  - Vault: KV v2 path (without mount)
  - AWS: Secrets Manager secret name / ARN (typically name)
- `inject-vault-agent.keys` (optional): JSON array string
  - example: `["DB_USER","DB_PASS"]`
  - empty/omitted: fetch all key-value pairs

### 2.3 Examples (Deployment / CronJob)

#### Example A: Deployment env injection (Vault)

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: myapp
  namespace: myns
spec:
  selector:
    matchLabels:
      app: myapp
  template:
    metadata:
      labels:
        app: myapp
        inject-vault-agent: "true" # webhook objectSelector filter
      annotations:
        inject-vault-agent: "true" # explicit opt-in (required)
        inject-vault-agent.backend: "vault"
        inject-vault-agent.path: "uat/myapp" # KV v2 path (without mount)
        inject-vault-agent.keys: '["DB_USER","DB_PASS"]'
    spec:
      containers:
        - name: myapp
          image: myrepo/myapp:1.0.0
```

#### Example B: CronJob env injection (AWS)

```yaml
apiVersion: batch/v1
kind: CronJob
metadata:
  name: nightly-job
  namespace: myns
spec:
  schedule: "0 2 * * *"
  jobTemplate:
    spec:
      template:
        metadata:
          labels:
            inject-vault-agent: "true"
          annotations:
            inject-vault-agent: "true"
            inject-vault-agent.backend: "aws"
            inject-vault-agent.path: "uat/myapp/cronjob-secret" # secret name / arn
        spec:
          serviceAccountName: my-sa
          restartPolicy: Never
          containers:
            - name: job
              image: myrepo/job:1.0.0
```

## 3. Secret sync (Secret label / annotations)

The sync worker lists Secrets labeled with `inject-vault-agent=true` and uses the same annotations (backend/path/keys) to fetch and overwrite `Secret.Data`.

### 3.1 Snapshot and revocation semantics

The Sync Worker owns all `Data` in a managed Secret. After a successful external fetch, the returned key-value snapshot replaces the complete `Secret.Data` map.

- A key removed from the remote snapshot is removed from the Kubernetes Secret during the next successful sync.
- A successful empty snapshot clears existing `Secret.Data`. An already empty Secret is not updated again.
- A failed fetch, denied request, or unknown backend preserves the previous data.
- When `inject-vault-agent.keys` selects a subset, that selected snapshot still replaces the complete map.

Keep application-managed keys in a separate Secret. Keys outside the remote snapshot are removed from a Secret managed by this worker.

## 4. Workload policy

When authorization is enabled, annotations describe a requested secret reference. Vault-Agent still checks the namespace, Pod ServiceAccount, backend, path, and keys before contacting the external backend. A request without a matching rule is denied.

Large installations can combine `namespace_globs` with `path_prefix_templates`, such as `teams/{{namespace}}/`. File and directory policy sources use the same rule format. See [`configs/policy.sample.yaml`](../configs/policy.sample.yaml) for a complete example.

Authorization metrics contain only fixed `surface`, `decision`, `reason`, and `backend` labels. Optional audit logging is disabled by default and omits paths, keys, RuleID values, object names, UIDs, credentials, and raw backend errors. Identity audit adds namespace and an available ServiceAccount only when it is enabled separately.
