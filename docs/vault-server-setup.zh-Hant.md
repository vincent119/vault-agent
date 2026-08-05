# Vault Server 設定（繁體中文）

本文件為單一 Kubernetes cluster 設定 Vault Kubernetes Auth，將 `vault-agent` ServiceAccount 綁定 Vault role，並限制該 role 只能讀取指定的 KV v2 path。

## 前置條件

- `kubectl` 已指向目標 cluster。
- `vault` CLI 已登入，且可管理 auth mount、policy 與 role。
- `vault-agent` namespace 與同名 ServiceAccount 已建立。
- Vault 可連線至 Kubernetes TokenReview API。

## 準備變數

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

`K8S_NAME` 是此 cluster 在 Vault 內的 auth mount。API endpoint 或 trust root 不同的 clusters 應使用不同 mount。

## 啟用 Kubernetes Auth

Reviewer credential 的設定取決於 Vault 的執行位置。

### Vault 執行於目標 Kubernetes cluster

Vault 可使用自身掛載的 ServiceAccount token 與 CA。此模式省略 `token_reviewer_jwt` 與 CA 欄位，讓 Vault 讀取並輪替本地 token file。

```bash
vault auth enable --path="$K8S_NAME" kubernetes

vault write "auth/$K8S_NAME/config" \
  kubernetes_host="$K8S_SERVER"
```

請依 Vault 官方 Kubernetes Auth 文件，授予 Vault ServiceAccount 建立 `tokenreviews.authentication.k8s.io` 的權限。

### Vault 執行於目標 Kubernetes cluster 外部

外部 Vault 需要明確的 TokenReview trust strategy。以下 token 只適合短時間 smoke test：

```bash
export SA_JWT_TOKEN="$(kubectl create token "$SA_NAME" \
  --namespace "$NAME_SPACE" --duration=1h)"

vault auth enable --path="$K8S_NAME" kubernetes

vault write "auth/$K8S_NAME/config" \
  token_reviewer_jwt="$SA_JWT_TOKEN" \
  kubernetes_host="$K8S_SERVER" \
  kubernetes_ca_cert="$CA_CERT"
```

此 credential 會到期。正式環境必須在到期前更新 Vault 設定，或採用 Vault 支援的其他 reviewer design。不要把長效 `kubernetes.io/service-account-token` Secret 當成未受管理的永久 credential。

## 建立 KV Policy

以下 policy 只允許讀取一個 KV v2 prefix。`org` 是 mount name，`data/uat/*` 是 API path。

```bash
vault policy write "$VAULT_POLICY" - <<'EOF'
path "org/data/uat/*" {
  capabilities = ["read"]
}
EOF
```

每個環境或 application 都應進一步縮小 prefix。即使啟用 Vault-Agent workload authorization，Vault policy 仍然必要。Vault policy 限制 Vault token 的 backend 權限，本地 workload policy 則判斷哪個 Kubernetes caller 可要求特定 backend 與 path。

## 將 ServiceAccount 綁定 Vault Role

```bash
vault write "auth/$K8S_NAME/role/$K8S_AUTH_ROLE" \
  bound_service_account_names="$SA_NAME" \
  bound_service_account_namespaces="$NAME_SPACE" \
  token_policies="$VAULT_POLICY" \
  ttl="1h"
```

Vault-Agent 需設定 `VAULT_ADDRESS`、`VAULT_AUTH_K8S_PATH=$K8S_NAME`、`VAULT_AUTH_K8S_ROLE=$K8S_AUTH_ROLE`，並以 `VAULT_MOUNT_PATH` 指定 KV mount。此模式不要設定靜態 `VAULT_TOKEN`。

Vault-Agent 會在初次登入時讀取 projected ServiceAccount token。Vault read 回傳 `403` 時，程式只會觸發一次協調後的重新認證，登入前會重新讀取目前的 token file。

參考文件：

- [Vault Kubernetes auth method](https://developer.hashicorp.com/vault/docs/auth/kubernetes)
- [Vault Kubernetes auth API](https://developer.hashicorp.com/vault/api-docs/auth/kubernetes)
- [`kubectl create token`](https://kubernetes.io/docs/reference/kubectl/generated/kubectl_create/kubectl_create_token/)
- [認證流程圖](architecture-diagrams.zh-Hant.md#2-vault-認證與取得-value-流程圖)
