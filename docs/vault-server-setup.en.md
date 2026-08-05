# Vault Server Setup (English)

This guide configures Vault Kubernetes auth for one cluster, binds the `vault-agent` ServiceAccount to a Vault role, and grants that role access to a limited KV v2 path.

## Prerequisites

- `kubectl` points to the target cluster.
- The `vault` CLI is authenticated with permission to manage auth mounts, policies, and roles.
- Namespace `vault-agent` and ServiceAccount `vault-agent` already exist.
- Vault can reach the Kubernetes TokenReview API.

## Prepare variables

```bash
export NAME_SPACE="vault-agent"
export SA_NAME="vault-agent"
export K8S_NAME="uat-eks"
export K8S_AUTH_ROLE="vault-agent"
export VAULT_POLICY="vault-agent-uat-policy"

export K8S_SERVER="$(kubectl config view --raw --minify --flatten \
  --output='jsonpath={.clusters[].cluster.server}')"
export CA_CERT="$(kubectl config view --raw --minify --flatten \
  --output='jsonpath={.clusters[].cluster.certificate-authority-data}' | base64 --decode)"
```

`K8S_NAME` is the Vault auth mount for this cluster. Use a distinct mount when clusters have different API endpoints or trust roots.

## Enable Kubernetes auth

The reviewer credential depends on where Vault runs.

### Vault running in the target Kubernetes cluster

Vault can use its own mounted ServiceAccount token and CA. In this mode, omit `token_reviewer_jwt` and the CA fields so Vault reads and rotates the local token file.

```bash
vault auth enable --path="$K8S_NAME" kubernetes

vault write "auth/$K8S_NAME/config" \
  kubernetes_host="$K8S_SERVER"
```

Grant Vault's ServiceAccount permission to create `tokenreviews.authentication.k8s.io` according to the official Vault Kubernetes auth guide.

### Vault running outside the target Kubernetes cluster

External Vault needs an explicit TokenReview trust strategy. The following token is suitable for a short smoke test only:

```bash
export SA_JWT_TOKEN="$(kubectl create token "$SA_NAME" \
  --namespace "$NAME_SPACE" --duration=1h)"

vault auth enable --path="$K8S_NAME" kubernetes

vault write "auth/$K8S_NAME/config" \
  token_reviewer_jwt="$SA_JWT_TOKEN" \
  kubernetes_host="$K8S_SERVER" \
  kubernetes_ca_cert="$CA_CERT"
```

This credential expires. Production must renew and replace it before expiry, or use another reviewer design supported by Vault. Do not create a long-lived `kubernetes.io/service-account-token` Secret as an undocumented permanent credential.

## Create the KV policy

The policy below grants read access to one KV v2 prefix. `org` is the mount name, and `data/uat/*` is its API path.

```bash
vault policy write "$VAULT_POLICY" - <<'EOF'
path "org/data/uat/*" {
  capabilities = ["read"]
}
EOF
```

Narrow the prefix for each environment or application. The Vault policy remains necessary even when Vault-Agent workload authorization is enabled. Vault enforces backend access for the Vault token. The local workload policy decides which Kubernetes caller may request a backend and path.

## Bind the ServiceAccount to a Vault role

```bash
vault write "auth/$K8S_NAME/role/$K8S_AUTH_ROLE" \
  bound_service_account_names="$SA_NAME" \
  bound_service_account_namespaces="$NAME_SPACE" \
  token_policies="$VAULT_POLICY" \
  ttl="1h"
```

Configure Vault-Agent with `VAULT_ADDRESS`, `VAULT_AUTH_K8S_PATH=$K8S_NAME`, `VAULT_AUTH_K8S_ROLE=$K8S_AUTH_ROLE`, and the KV mount in `VAULT_MOUNT_PATH`. Do not set a static `VAULT_TOKEN` for this mode.

Vault-Agent reads its projected ServiceAccount token during initial login. A Vault read returning `403` triggers one coordinated reauthentication attempt, which rereads the current token file before login.

References:

- [Vault Kubernetes auth method](https://developer.hashicorp.com/vault/docs/auth/kubernetes)
- [Vault Kubernetes auth API](https://developer.hashicorp.com/vault/api-docs/auth/kubernetes)
- [`kubectl create token`](https://kubernetes.io/docs/reference/kubectl/generated/kubectl_create/kubectl_create_token/)
- [Authentication flow diagram](architecture-diagrams.en.md#2-vault-authentication-and-fetching-values)
