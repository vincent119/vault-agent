# 部署（Kubernetes / Kustomize）— 繁體中文

baseline manifests 位於 `deployments/kustomize/base/`：

```bash
kubectl apply -k deployments/kustomize/base
```

## 重點

- Webhook 設定：`failurePolicy: Ignore`（避免 webhook 異常阻塞 Pod CREATE）
- Webhook 過濾：`objectSelector` 只處理 `inject-vault-agent=true` 的 Pod
- 安全性：Deployment 預設以 non-root（UID/GID 10000）執行
- TLS：Deployment 掛載 `vault-agent-tls`，並以 `TLS_CERT_FILE` / `TLS_KEY_FILE` 啟用 HTTPS

## 設定注入

Deployment 透過環境變數注入設定（例如 `APP_ENV`、`APP_PORT`、`K8S_NAMESPACE`），以及透過 `envFrom.secretRef` 讀取敏感設定（例如 Vault/AWS 憑證）。

> 建議：敏感資訊（Vault token、AWS credentials、metrics basic auth 等）一律放 Secret；非敏感設定放 ConfigMap 或直接在 Deployment env 設定。

## 安全部署順序

1. 確認 control plane 可為 Admission Webhook 配置 client certificate 或 bearer token。
2. 將 client CA 或 bearer token 以 Kubernetes Secret 掛載，禁止提交 credential literal。
3. 選擇 `authorization.policy_file` 或 `authorization.policy_dir`，不得同時設定。
4. 為每個受管 namespace 建立 RoleBinding，只授予 vault-agent 對 Secret 的 `list`、`update`。
5. 驗證 `/mutate` 使用 `443 -> 8443`，probe 與 metrics 使用 operations port `8081`。
6. 完成合法與拒絕案例後才啟用 Webhook；平台無法提供 caller credential 時維持 disabled，不得退回匿名模式。

Rollback 時先將 Webhook auth mode 切回 disabled，再回復 Service 或 deployment；不要以放寬 RBAC 作為 rollback。
