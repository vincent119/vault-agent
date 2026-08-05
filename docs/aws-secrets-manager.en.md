# AWS Secrets Manager (English)

Vault-Agent reads a JSON secret through the AWS SDK and returns selected keys or the complete key-value set. The SDK uses its default credential chain, so EKS should provide Pod-scoped credentials through EKS Pod Identity or IAM Roles for Service Accounts (IRSA). Static AWS access keys are not required in the repository or Deployment.

## Create and inspect a secret

The following commands use `ap-southeast-1` and a sample path. Replace both values for your environment.

```bash
aws secretsmanager create-secret \
  --name "devops/project/vault-agent-secret" \
  --description "Vault Agent test secret" \
  --secret-string '{"username":"admin","password":"[PASSWORD]"}' \
  --region ap-southeast-1

aws secretsmanager get-secret-value \
  --secret-id "devops/project/vault-agent-secret" \
  --region ap-southeast-1
```

The second command prints secret material to the terminal. Use it only from an authorized workstation and keep shell history, CI logs, and support records free of the response.

## Least-privilege IAM policy

Vault-Agent calls `secretsmanager:GetSecretValue`. Scope that action to the exact secret ARN pattern needed by this workload.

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

Attach this policy to one application role. Do not attach it to the EKS node role, because every Pod able to reach node credentials could inherit broader access.

## Connect the role to the ServiceAccount

Choose one EKS mechanism:

- **EKS Pod Identity** associates the IAM role, Kubernetes namespace, and ServiceAccount through an EKS association. It does not require a ServiceAccount annotation.
- **IRSA** places the role ARN in the ServiceAccount annotation and restricts the trust policy to the cluster OIDC provider, namespace, and ServiceAccount.

The base manifests use ServiceAccount `vault-agent` in namespace `vault-agent`. Keep the AWS role boundary aligned with the workload authorization policy loaded from `/app/policy`. IAM controls access at AWS, while the local policy controls which Kubernetes workload may request each backend and path. Both checks are required for defense in depth.

AWS references:

- [Grant Kubernetes workloads access to AWS](https://docs.aws.amazon.com/eks/latest/userguide/service-accounts.html)
- [Create an EKS Pod Identity association](https://docs.aws.amazon.com/eks/latest/userguide/pod-id-association.html)
- [IAM roles for service accounts](https://docs.aws.amazon.com/eks/latest/userguide/iam-roles-for-service-accounts.html)
