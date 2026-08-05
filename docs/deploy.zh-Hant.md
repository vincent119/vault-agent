# 部署（Kubernetes / Kustomize，繁體中文）

基礎 manifests 位於 `deployments/kustomize/base/`：

```bash
kubectl apply -k deployments/kustomize/base
```

## 重點

- Webhook 設定：最終使用 `failurePolicy: Fail`，Webhook 異常時阻止 opt-in Pod 缺少機密仍繼續建立
- Webhook 過濾：`objectSelector` 只處理 `inject-vault-agent=true` 的 Pod
- 高可用：2 replicas、RollingUpdate `maxUnavailable: 0` / `maxSurge: 1`、PDB `minAvailable: 1`
- 安全性：Deployment 預設以 non-root（UID/GID 10000）執行
- TLS：Deployment 掛載 `vault-agent-tls`，並以 `TLS_CERT_FILE` / `TLS_KEY_FILE` 啟用 HTTPS

## 設定注入

Deployment 透過環境變數注入設定（例如 `APP_ENV`、`APP_PORT`、`K8S_NAMESPACE`），以及透過 `envFrom.secretRef` 讀取敏感設定（例如 Vault/AWS 憑證）。

Base Deployment 將 `K8S_NAMESPACE` 固定為 `vault-agent`，Sync Worker 只會列與更新該 namespace 的 Secret。對應的 RoleBinding 也只在 `vault-agent` namespace 授予 Secret `get`、`list`、`update`。`get` 用於更新衝突後取得最新 ResourceVersion。若 overlay 改變 `K8S_NAMESPACE`，必須同時在目標 namespace 建立對應的 RoleBinding。

敏感資訊（Vault token、AWS credentials、metrics Basic Auth 等）應放在 Secret。非敏感設定可放在 ConfigMap 或 Deployment env。

## Webhook caller authentication 前置條件

Base Deployment 明確設定 `WEBHOOK_AUTH_MODE=bearer`，並把外部提供的 Secret `vault-agent-webhook-auth` 掛載到 `/etc/vault-agent/webhook-auth`。Kustomize 不會產生這個 Secret，也不會產生 bearer token。Secret 必須在 rollout 前存在，而且 data key 必須是 `token`。

先列出 Secret keys，不要輸出 credential value：

```bash
kubectl get secret vault-agent-webhook-auth \
  --namespace vault-agent \
  --output go-template='{{range $key, $value := .data}}{{printf "%s\n" $key}}{{end}}'
```

若缺少 `token`，從受控檔案建立或更新 Secret。不要把 token literal 放進 shell history、Kustomize literals 或 Git：

```bash
kubectl create secret generic vault-agent-webhook-auth \
  --namespace vault-agent \
  --from-file=token=/secure/path/webhook-bearer-token \
  --dry-run=client \
  --output yaml | kubectl apply --filename -
```

Secret 只讓 Vault-Agent 取得預期 credential。API Server 呼叫 `/mutate` 時也必須送出 `Authorization: Bearer <相同 token>`。Kubernetes 透過 Admission controller 的 `kubeConfigFile` 設定 API Server 對 Webhook 使用的 bearer token 或 client certificate，`MutatingWebhookConfiguration.clientConfig` 本身沒有 bearer token 欄位。請先確認 control plane 平台提供此設定能力，再啟用 bearer 或 mTLS。Managed control plane 若未提供這個能力，單獨建立 Secret 只能讓 Pod 啟動，後續 admission requests 仍會被拒絕。

參考：[Kubernetes Dynamic Admission Control](https://kubernetes.io/docs/reference/access-authn-authz/extensible-admission-controllers/)、[WebhookAdmission Configuration](https://kubernetes.io/docs/reference/config-api/apiserver-webhookadmission.v1/)。

Logger 使用 zlogger v1.1.0 strict `ConfigPatch` contract。未知的 level、format、output、重複 output 或不安全的 `file_name` 會使 Pod 啟動失敗。Prod overlay 使用不含 ANSI 顏色碼的 JSON console。若另行啟用 file output，預設 `log_path` 是 `./logs`，新建目錄與檔案權限為 `0700` 與 `0600`。目前 Deployment 沒有提供 file volume、rotation 或額外 permission 設定。

Logger 在單一 process 只執行一次 `Configure`。Server shutdown 寫完最後一筆 log 後會先執行 `Sync`，再執行 cleanup。初始化失敗會在建立 Vault／AWS client、worker 或 HTTP listener 前停止程式。

Base Deployment 設定六個 `SECRET_FETCH_*` 環境變數。預設的 4 秒是單一 logical fetch 的完整預算，低於 Admission Webhook 的 5 秒 `timeoutSeconds`，保留 response encoding 與 network 回傳時間。Overlay 調整 Webhook timeout 時，也要重新檢查 fetch 總預算。

`MAX_CONCURRENT_REQUESTS=16` 與 `MAX_QUEUED_REQUESTS=32` 分別套用到 Vault 和 AWS。Queue 滿時，新的 unique fetch 會立即失敗。相同 in-flight 讀取的 followers 不占 queue。調高容量前先檢查 backend quota、Pod CPU、memory 與下列 metrics。Workload 無法透過 Pod annotation 覆寫容量。

## Vault Kubernetes token輪替

Kubernetes Auth 使用 Pod 既有的 projected ServiceAccount token，不需要新增環境變數、volume 或 RBAC。初次登入與每次實際重新認證都會重新讀取預設 token file，並建立新的 `KubernetesAuth`。Kubelet 輪替檔案後，下一次 Vault login 會使用最新 JWT。

重新認證只在 Vault Secret read 回傳 `403` 時觸發。每個 logical fetch 最多執行一次 auth recovery 與一次驗證重讀。同一 token generation 的並行 `403` 由單一 leader 讀檔及登入，其他 waiters 共用結果。讀檔或登入失敗時維持 fail closed，也不會退回舊 JWT。此機制沒有背景 watcher、主動 refresh 或自訂 token path，static Vault token 模式不受影響。

## Startup readiness

Process 啟動後，`/readyz` 初始回傳 `503`。Application 先載入並驗證 Webhook TLS certificate/key pair，再依序 bind Webhook 與 operations listeners。兩個 listeners 都成功後，`/readyz` 才切換為 `200`。若 operations listener bind 失敗，application 會關閉已取得的 Webhook listener 並退出。

Ready 代表此 process 已準備好 TLS key pair，並取得兩個 listeners。它不驗證真實 TLS handshake、AdmissionReview、Vault／AWS 存取、Kubernetes API 呼叫或 Sync Worker 首輪同步。外部 backend 暫時故障不會把所有 Webhook replicas 移出 Service endpoints。

啟動排障時，先檢查 Pod logs 中的 `load webhook TLS key pair`、`bind webhook listener` 或 `bind operations listener` 錯誤，再檢查 certificate/key 掛載與 `8443`、`8081` ports。排障紀錄不得包含 certificate、private key、token 或完整 AdmissionReview。`/healthz` 在 process 存活期間維持 `200`。Shutdown 或 server runtime error 會讓 `/readyz` 回到 `503`。

## Webhook 高可用與 fail-closed rollout

正式 prod overlay 使用 `failurePolicy: Fail`。只有 namespace opt-in 且 Pod label 為 `inject-vault-agent=true` 的 CREATE 會呼叫 Webhook。非 opt-in Pod 不受本 Webhook failure policy 影響。

Deployment 使用 2 replicas 與 RollingUpdate 0/1。PDB `minAvailable: 1` 只保護 voluntary eviction，不保證 node、zone、control plane、TLS 或外部 backend 故障時零中斷。Hostname 使用 `ScheduleAnyway` topology spread。zone 只採 preferred pod anti-affinity，因此拓撲不足時仍可能把兩個 replicas 排在同一 failure domain。

首次遷移必須分兩階段，不得直接從舊版單 replica `Ignore` 跳到正式 prod：

```bash
# Phase 1：以相同 prod 設定建立 HA，但暫時維持 Ignore
kubectl apply --dry-run=server -k deployments/kustomize/overlays/prod-fail-open
kubectl apply -k deployments/kustomize/overlays/prod-fail-open
kubectl rollout status deployment/vault-agent -n vault-agent
kubectl get endpointslice -n vault-agent -l kubernetes.io/service-name=vault-agent

# Phase 2：確認兩個 ready endpoints 後切回正式 fail closed
kubectl apply --dry-run=server -k deployments/kustomize/overlays/prod
kubectl apply -k deployments/kustomize/overlays/prod
kubectl rollout status deployment/vault-agent -n vault-agent
kubectl get mutatingwebhookconfiguration vault-agent -o jsonpath='{.webhooks[0].failurePolicy}{"\n"}'
```

執行 Phase 2 前，確認至少有兩個可排程 node，並檢查實際 node/zone 分布。`prod-fail-open` 只供首次遷移與緊急 rollback，不得作為長期 desired state。

若切換後發生 admission outage，先重新套用 fail-open overlay 解除阻塞，再 rollback Deployment：

```bash
kubectl apply -k deployments/kustomize/overlays/prod-fail-open
kubectl rollout undo deployment/vault-agent -n vault-agent
kubectl rollout status deployment/vault-agent -n vault-agent
```

修復後必須重新完成 Phase 1 驗證，再套用 prod overlay 回復 `Fail`。Rollback 不得停用 caller authentication、workload authorization或放寬 RBAC。

監控至少包含 desired/available replicas、Pod readiness/restarts 與 Service ready endpoints。平台可取得時再加入 API Server admission webhook failure、rejection 與 latency。否則使用 synthetic opt-in admission、Kubernetes events 與 audit data 補足。監控資料不得包含 secret path、keys、token 或完整 AdmissionReview。

## 優雅終止時間預算

Base Deployment 使用以下固定時間軸：

1. Pod 進入 terminating 後，kubelet 執行 5 秒 native `preStop.sleep`，等待 Endpoint propagation。
2. kubelet 送出 `SIGTERM`，application 將 `/readyz` 切換為 `503`。
3. HTTP、背景 Worker 與 tracer 共用 30 秒 cleanup budget。
4. `terminationGracePeriodSeconds` 為 45 秒，因此保留 10 秒給訊號傳遞與 runtime 收尾。

preStop 使用 Kubernetes 原生 sleep action，不使用 `exec` 或 shell，因為 production container 是 Chainguard static image。5 秒只提供 bounded propagation window，不代表所有 ingress、load balancer 或 CNI 都能保證在期限內完成更新。

Application收到termination signal後會先取消external Secret fetch lifecycle，再關閉HTTP servers並等待背景Worker。Active call、queue wait、retry backoff、Vault re-auth與shared in-flight operation都會收到context cancellation。這不會建立或保留Secret cache。

部署前先驗證本地 Kustomize render：

```bash
kubectl kustomize deployments/kustomize/base
kubectl kustomize deployments/kustomize/overlays/prod
```

release 前必須使用目標 cluster 執行 server-side dry-run，確認 cluster API 支援 native lifecycle sleep：

```bash
kubectl apply --dry-run=server -k deployments/kustomize/overlays/prod
```

若目標 cluster 拒絕 native sleep 欄位，應回復前一版 manifest 或經審查後只移除 preStop hook並保留 45 秒 termination budget。不得改成 static image 無法執行的 `exec sleep`。

## 安全部署順序

1. 先執行 `make policy-validate`，同時驗證 canonical 單檔與 `configs/policies/` 目錄。CI 也會在 image build 前執行相同 gate。
2. 確認 control plane 可為 Admission Webhook 配置 client certificate 或 bearer token。
3. 將 client CA 或 bearer token 以 Kubernetes Secret 掛載，禁止提交 credential literal。
4. Kubernetes deployment 預設使用 `AUTHORIZATION_POLICY_DIR=/app/policy` 載入 ConfigMap 內的多個 policy YAML，並以 `AUTHORIZATION_RELOAD_INTERVAL_SECONDS=30` 定期重載。若改用 `authorization.policy_file`，不得同時設定 `policy_dir`。
5. `AUTHORIZATION_AUDIT_ENABLED` 與 `AUTHORIZATION_AUDIT_INCLUDE_IDENTITY` 預設皆為 `false`。若啟用 identity audit，必須先確認集中式日誌的存取控制、保存期限與容量，且不得以 pipeline 補入 secret path、keys、RuleID 或 raw error。
6. 確認 `K8S_NAMESPACE` 與 RoleBinding 位於同一個受管 namespace，並只授予 vault-agent 對 Secret 的 `get`、`list`、`update`。
7. 驗證 `/mutate` 使用 `443 -> 8443`，probe 與 metrics 使用 operations port `8081`。

授權決策可用下列低基數查詢觀察，不需啟用 audit：

```promql
sum by (surface, decision, reason, backend) (
  rate(vault_agent_authorization_decisions_total[5m])
)
```

Caller authentication與Admission contract使用獨立的14-series安全閘門counter：

```promql
sum by (gate, decision, reason) (
  rate(vault_agent_admission_security_decisions_total[5m])
)
```

`caller_authentication`拒絕增加但`admission_contract`沒有對應流量時，請先檢查control plane credential與Webhook authentication設定。`admission_contract`拒絕增加時，再檢查送入的AdmissionReview契約。監控或log pipeline不得補入principal、token、certificate、Authorization header、Admission UID、namespace、request body或secret metadata。

External Secret fetch使用固定低基數metrics：

```promql
sum by (backend, result) (
  rate(vault_agent_secret_fetch_requests_total[5m])
)

sum by (backend) (
  rate(vault_agent_secret_fetch_retries_total[5m])
)

vault_agent_secret_fetch_inflight
vault_agent_secret_fetch_queue_depth
```

`requests_total`只有`vault|aws`與`success|not_found|failed|timeout|canceled|overloaded`共12組series。`shared_total`表示加入既有in-flight operation的caller數。既有`secret_fetch_duration_seconds`包含queue、backoff與shared等待時間。Metric、log與trace不得補入path、keys、Secret value、ARN、Vault URL、credential、raw backend error或flight digest。

8. 依上方兩階段程序確認2個ready endpoints，再把failure policy切為`Fail`。
9. 完成合法與拒絕案例後才讓 namespace opt in。平台無法提供 caller credential 時，不要啟用 Webhook，也不要退回匿名模式。
10. 確認 `/readyz` 啟動時先為 `503`，兩個 listeners 完成後為 `200`，收到 termination signal 後回到 `503`。`/healthz` 在 process 存活期間維持 `200`。

## Policy hot reload 維運

- ConfigMap 更新後的總收斂時間包含 kubelet propagation delay 與最多一個 reload interval，不保證所有 Pod 同時切換。
- `vault_agent_policy_generation` 是 Pod 內的計數器。判斷多副本是否健康時，需同時檢查各 Pod 的 reload failure 數量與最後成功時間，不能只比較 generation 數字。
- 無效候選、空目錄或更新中的混合來源不會發布，Pod 會保留 last-known-good policy 並維持 ready。若更新目的是撤銷權限，failure 必須立即處理，否則舊權限仍然有效。
- 撤銷全部權限時部署有效的空規則 policy，不得刪除全部 ConfigMap keys。
- 緊急停用 hot reload 可將 `AUTHORIZATION_RELOAD_INTERVAL_SECONDS` 設為 `0` 並 rollout。這不會停用 authorization，只會回到 startup-only 載入。

Rollback 時使用 `prod-fail-open` 暫時解除 admission 阻塞，再回復 Deployment。不得停用 Webhook authentication、authorization 或放寬 RBAC。
