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

## 優雅終止時間預算

Base Deployment 使用以下固定時間軸：

1. Pod 進入 terminating 後，kubelet 執行 5 秒 native `preStop.sleep`，等待 Endpoint propagation。
2. kubelet 送出 `SIGTERM`，application 將 `/readyz` 切換為 `503`。
3. HTTP、背景 Worker 與 tracer 共用 30 秒 cleanup budget。
4. `terminationGracePeriodSeconds` 為 45 秒，因此保留 10 秒給訊號傳遞與 runtime 收尾。

preStop 使用 Kubernetes 原生 sleep action，不使用 `exec` 或 shell，因為 production container 是 Chainguard static image。5 秒只提供 bounded propagation window，不代表所有 ingress、load balancer 或 CNI 都能保證在期限內完成更新。

部署前先驗證本地 Kustomize render：

```bash
kubectl kustomize deployments/kustomize/base
kubectl kustomize deployments/kustomize/overlays/prod
```

release 前必須使用目標 cluster 執行 server-side dry-run，確認 cluster API 支援 native lifecycle sleep：

```bash
kubectl apply --dry-run=server -k deployments/kustomize/overlays/prod
```

若目標 cluster 拒絕 native sleep 欄位，應回復前一版 manifest 或經審查後只移除 preStop hook並保留 45 秒 termination budget；不得改成 static image 無法執行的 `exec sleep`。

## 安全部署順序

1. 先執行 `make policy-validate`，同時驗證 canonical 單檔與 `configs/policies/` 目錄；CI 也會在 image build 前執行相同 gate。
2. 確認 control plane 可為 Admission Webhook 配置 client certificate 或 bearer token。
3. 將 client CA 或 bearer token 以 Kubernetes Secret 掛載，禁止提交 credential literal。
4. Kubernetes deployment 預設使用 `AUTHORIZATION_POLICY_DIR=/app/policy` 載入 ConfigMap 內的多個 policy YAML；若改用 `authorization.policy_file`，不得同時設定 `policy_dir`。
5. 為每個受管 namespace 建立 RoleBinding，只授予 vault-agent 對 Secret 的 `list`、`update`。
6. 驗證 `/mutate` 使用 `443 -> 8443`，probe 與 metrics 使用 operations port `8081`。
7. 完成合法與拒絕案例後才啟用 Webhook；平台無法提供 caller credential 時維持 disabled，不得退回匿名模式。
8. 確認 `/readyz` 正常為 `200`，收到 termination signal 後為 `503`，且 `/healthz` 在 process 存活期間維持 `200`。

Rollback 時先將 Webhook auth mode 切回 disabled，再回復 Service 或 deployment；不要以放寬 RBAC 作為 rollback。
