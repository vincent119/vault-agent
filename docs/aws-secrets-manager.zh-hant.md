# AWS Secrets Manager（繁體中文）

Vault-Agent 透過 AWS SDK 讀取 JSON secret，再回傳指定 keys 或完整 key-value 集合。SDK 使用預設 credential chain，因此 EKS 應透過 EKS Pod Identity 或 IAM Roles for Service Accounts（IRSA）提供 Pod 專屬 credential。版本庫與 Deployment 不需要保存靜態 AWS access key。

## 建立與檢查 Secret

以下指令使用 `ap-southeast-1` 與範例路徑，請依環境替換。

```bash
aws secretsmanager create-secret \
  --name "devops/project/vault-agent-secret" \
  --description "Vault Agent 測試用 Secret" \
  --secret-string '{"username":"admin","password":"[PASSWORD]"}' \
  --region ap-southeast-1

aws secretsmanager get-secret-value \
  --secret-id "devops/project/vault-agent-secret" \
  --region ap-southeast-1
```

第二個指令會把機密內容印到 terminal。只在已授權的工作站執行，並避免讓 response 進入 shell history、CI log 或支援紀錄。

## 最小權限 IAM Policy

Vault-Agent 會呼叫 `secretsmanager:GetSecretValue`。請將此 action 限定在 workload 實際需要的 secret ARN pattern。

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": "secretsmanager:GetSecretValue",
      "Resource": "arn:aws:secretsmanager:ap-southeast-1:<aws_account_id>:secret:devops/project/vault-agent-secret-*"
    }
  ]
}
```

將 Policy 附加到單一 application role。不要綁定 EKS node role，否則能取得 node credential 的其他 Pod 可能繼承過大的權限。

## 將 IAM Role 綁定 ServiceAccount

EKS 可選擇以下一種機制：

- **EKS Pod Identity** 透過 EKS association 綁定 IAM role、Kubernetes namespace 與 ServiceAccount，不需要 ServiceAccount annotation。
- **IRSA** 將 role ARN 放在 ServiceAccount annotation，並在 trust policy 限定 cluster OIDC provider、namespace 與 ServiceAccount。

基礎 manifests 使用 `vault-agent` namespace 內的 `vault-agent` ServiceAccount。AWS role 的權限邊界應與 `/app/policy` 載入的 workload authorization policy 對齊。IAM 負責 AWS 端授權，本地 policy 則判斷哪個 Kubernetes workload 可要求特定 backend 與 path，兩層都應保留。

AWS 參考文件：

- [授予 Kubernetes workloads AWS 權限](https://docs.aws.amazon.com/eks/latest/userguide/service-accounts.html)
- [建立 EKS Pod Identity association](https://docs.aws.amazon.com/eks/latest/userguide/pod-id-association.html)
- [IAM roles for service accounts](https://docs.aws.amazon.com/eks/latest/userguide/iam-roles-for-service-accounts.html)
