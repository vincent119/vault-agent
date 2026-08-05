# Annotation / Label 規格（繁體中文）

本文件描述 Vault-Agent 的注入與同步規格（Pod / Secret 上的 label 與 annotation）。

## 0. 先選擇介接模式

Vault-Agent 提供兩種不同的介接模式。兩者都使用 `inject-vault-agent=true`，但標記的 Kubernetes resource、輸出形式與安全前置條件不同。

| 需求 | Pod Webhook 注入 | Secret 背景同步 |
| --- | --- | --- |
| 輸出 | Pod container 環境變數 | Kubernetes `Secret.Data` |
| label 位置 | `spec.template.metadata.labels` | Secret `metadata.labels` |
| annotations 位置 | `spec.template.metadata.annotations` | Secret `metadata.annotations` |
| 觸發時機 | Pod CREATE admission | `sync.interval_seconds` 週期掃描 |
| Authorization rule | `webhook_rules` | `sync_rules` |
| Caller authentication | 需要 bearer 或 mTLS | 不經過 Admission Webhook，不需要 |
| Kubernetes RBAC | 不靠 Secret API 寫入 | 受管 namespace 需要 Secret `get/list/update` |
| 適合場景 | 應用直接讀取 env | 應用以 volume 或 `envFrom` 使用 Kubernetes Secret |

不要為了 Secret 背景同步，在 Pod template 額外加上 `inject-vault-agent=true` label。這會觸發 Admission Webhook，卻不會幫助 Sync Worker 掃描 Secret。

## 1. Webhook 過濾（Label）

### 1.1 Namespace Label（必填）

Mutating Webhook 透過 `MutatingWebhookConfiguration.namespaceSelector` 過濾請求，只處理帶有以下 label 的 Namespace 內的 Pod：

- `vault-agent.io/admission-webhooks: "enabled"`

若 Namespace 上沒有此 label，API Server 不會將任何請求轉發給 vault-agent，無論 Pod 本身如何設定都無效。

```bash
kubectl label namespace <your-namespace> vault-agent.io/admission-webhooks=enabled
```

或以 GitOps 方式管理，新增 `namespace.yaml`：

```yaml
apiVersion: v1
kind: Namespace
metadata:
  name: <your-namespace>
  labels:
    vault-agent.io/admission-webhooks: "enabled"
```

### 1.2 Pod Label（必填）

Mutating Webhook 同時透過 `MutatingWebhookConfiguration.objectSelector` 過濾請求，只處理符合以下 label 的 Pod：

- `inject-vault-agent: "true"`

> 定義位置：`deployments/kustomize/base/admission.yaml`
> **注意**：此 label 必須加在 **`spec.template.metadata.labels`**（Pod template），而非 Deployment 頂層的 `metadata.labels`。加在錯誤位置不會報錯，但 webhook 的 `objectSelector` 比對的是 Pod 物件本身的 label，Deployment 的 label 不會繼承到 Pod 上。

```yaml
spec:
  template:
    metadata:
      labels:
        app: myapp
        inject-vault-agent: "true"  # ← 正確位置
```

## 2. Pod 注入（Annotations）

### 2.1 啟用注入

- `inject-vault-agent: "true"`（必填）

### 2.2 指定 backend / path / keys

- `inject-vault-agent.backend`：`vault`（預設）或 `aws`
- `inject-vault-agent.path`：機密路徑（必填）
  - Vault：KV v2 的 path（不含 mount）
  - AWS：Secrets Manager 的 secret name / ARN（實務上通常用 name）
- `inject-vault-agent.keys`（可選）：JSON array 字串
  - 例：`["DB_USER","DB_PASS"]`
  - 空/未填：取全部 key-value

### 2.3 範例（Deployment / CronJob）

#### 範例 A：Deployment 注入 env（Vault）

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
        inject-vault-agent: "true" # webhook objectSelector 過濾
      annotations:
        inject-vault-agent: "true" # 明確 opt-in（必填）
        inject-vault-agent.backend: "vault"
        inject-vault-agent.path: "uat/myapp" # KV v2 path（不含 mount）
        inject-vault-agent.keys: '["DB_USER","DB_PASS"]'
    spec:
      containers:
        - name: myapp
          image: myrepo/myapp:1.0.0
```

#### 範例 B：CronJob 注入 env（AWS）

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

## 3. Secret 同步（Secret 的 label / annotations）

背景同步 Worker 會掃描帶有 label `inject-vault-agent=true` 的 Secret，並使用 **同一組 annotations**（backend/path/keys）重新拉取並覆寫 `Secret.Data`。

> Sync Worker 仍以 label 進行掃描過濾（見程式碼內 selector：`inject-vault-agent=true`）。

### 3.1 Config file 介接範例

下列 Secret 由 Sync Worker 從 Vault 同步。Vault 回傳的 `CONFIG_FILE_CONTENT` 會成為 Kubernetes Secret key：

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: myapp-config
  namespace: myns
  labels:
    inject-vault-agent: "true"
  annotations:
    inject-vault-agent.backend: "vault"
    inject-vault-agent.path: "teams/myapp/config"
type: Opaque
```

Deployment 只負責掛載這個 Secret，Pod template 不需要 Vault-Agent label 或 annotations：

```yaml
spec:
  template:
    metadata:
      labels:
        app: myapp
    spec:
      containers:
        - name: myapp
          volumeMounts:
            - name: config
              mountPath: /app/config/config.yaml
              subPath: config.yaml
              readOnly: true
      volumes:
        - name: config
          secret:
            secretName: myapp-config
            items:
              - key: CONFIG_FILE_CONTENT
                path: config.yaml
```

此模式還必須同時滿足：

- `K8S_NAMESPACE` 設為 `myns`。
- `myns` 內的 RoleBinding 將 Secret `get/list/update` 授予 Vault-Agent ServiceAccount。
- `sync_rules` 允許 namespace `myns`、backend `vault` 與 path prefix `teams/myapp/config`。
- Vault 本身的 role/policy 允許 Vault-Agent 讀取該 path。

### 3.2 快照與撤銷語意

受管 Secret 的 `Data` 由 Sync Worker 專屬管理。外部機密 fetch 成功後，回傳的 key-value 完整快照會取代整個 `Secret.Data`，不會與現有資料 merge。

- 遠端快照已缺少的 key 會從 Kubernetes Secret 移除，使機密撤銷能在下次成功同步時生效。
- 成功取得空集合時，現有 `Secret.Data` 會被清空。若原本已為空，不會發出無效 Update。
- fetch 失敗、未授權或 backend 未知時，保留原 `Secret.Data`，不會將錯誤解讀為空集合。
- 即使 `inject-vault-agent.keys` 只指定部分 key，fetcher 回傳的選定快照仍會取代整個 `Secret.Data`。

受管 Secret 內不要混放手動維護的 key。遠端快照不含這些 key，下次成功同步時會將它們移除。

## 4. Workload policy

Authorization 啟用時，annotation 只描述機密引用要求。Vault-Agent 仍會依 namespace、Pod ServiceAccount、backend、path 與 keys 判斷是否放行，未匹配規則時會在外部 fetch 前拒絕。

大量 namespace 可使用 `namespace_globs` 搭配 `path_prefix_templates`，例如 `teams/{{namespace}}/`。單檔與目錄規則格式相同，完整範例見 `configs/policy.sample.yaml`。

授權決策 metrics 只使用固定的 surface、decision、reason、backend，不會記錄本頁 annotations 的 path 或 keys。選配 audit 預設關閉。即使啟用，也不會記錄 path、keys、RuleID、Pod／Secret name、UID、credential 或 raw backend error。只有另外啟用 identity audit 時，才會加入 namespace，以及 Webhook 請求可取得的 ServiceAccount。
