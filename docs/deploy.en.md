# Deployment (Kubernetes / Kustomize) — English

Baseline manifests live in `deployments/kustomize/base/`:

```bash
kubectl apply -k deployments/kustomize/base
```

## Notes

- Webhook: final state uses `failurePolicy: Fail` for opt-in Pods
- Filtering: `objectSelector` processes only Pods labeled `inject-vault-agent=true`
- High availability: two replicas, RollingUpdate `maxUnavailable: 0` / `maxSurge: 1`, and PDB `minAvailable: 1`
- Security: runs as non-root by default (UID/GID 10000)
- TLS: Deployment mounts `vault-agent-tls` and enables HTTPS via `TLS_CERT_FILE` / `TLS_KEY_FILE`

## Configuration injection

The Deployment injects config via env vars (e.g. `APP_ENV`, `APP_PORT`, `K8S_NAMESPACE`) and sensitive values via `envFrom.secretRef`.

Recommendation: keep secrets in Kubernetes Secret (Vault token, AWS creds, metrics basic auth, etc.) and non-sensitive settings in ConfigMap or Deployment env.

## Startup readiness

`/readyz` initially returns `503`. The process loads and validates the webhook TLS certificate/key pair, then binds the webhook and operations listeners. It changes readiness to `200` only after both listeners are bound. If the operations bind fails, the process closes the webhook listener and exits without leaving a partially started socket.

Ready means that this process prepared the TLS key pair and acquired both listeners. It does not prove a real TLS handshake, AdmissionReview, Vault/AWS access, Kubernetes API access, or the first Sync Worker pass. A temporary external backend failure does not remove all webhook replicas from Service endpoints.

For startup failures, check Pod logs for `load webhook TLS key pair`, `bind webhook listener`, or `bind operations listener`, then verify the certificate/key mounts and ports 8443 and 8081. Never record certificates, private keys, tokens, or complete AdmissionReview bodies. `/healthz` remains `200` while the process is alive; shutdown or a server runtime error changes `/readyz` back to `503`.

## High availability and fail-closed rollout

The prod overlay is fail closed. Only namespaces that opt in and Pods labeled `inject-vault-agent=true` call this webhook.

Use the transition overlay before the first fail-closed rollout:

```bash
kubectl apply --dry-run=server -k deployments/kustomize/overlays/prod-fail-open
kubectl apply -k deployments/kustomize/overlays/prod-fail-open
kubectl rollout status deployment/vault-agent -n vault-agent
kubectl get endpointslice -n vault-agent -l kubernetes.io/service-name=vault-agent

kubectl apply --dry-run=server -k deployments/kustomize/overlays/prod
kubectl apply -k deployments/kustomize/overlays/prod
kubectl rollout status deployment/vault-agent -n vault-agent
```

Verify two ready endpoints before applying the prod overlay. The PDB only protects voluntary eviction. Hostname spreading and zone preference are best effort and do not guarantee zero downtime.

For emergency rollback, apply `overlays/prod-fail-open` first, then roll back the Deployment. Restore the prod overlay after recovery. Do not disable caller authentication or authorization, and do not widen RBAC.

Monitor desired and available replicas, Pod readiness and restarts, Service ready endpoints, and available API Server admission telemetry. Do not include secret paths, keys, tokens, or complete AdmissionReview bodies in telemetry.
