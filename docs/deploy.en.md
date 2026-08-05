# Deployment (Kubernetes / Kustomize, English)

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

The base Deployment pins `K8S_NAMESPACE` to `vault-agent`, so the Sync Worker lists and updates Secrets only in that namespace. The matching RoleBinding grants only Secret `get`, `list`, and `update` in the `vault-agent` namespace. The worker uses `get` to retrieve the latest ResourceVersion after an update conflict. If an overlay changes `K8S_NAMESPACE`, create the matching RoleBinding in the target namespace as well.

Recommendation: keep secrets in Kubernetes Secret (Vault token, AWS creds, metrics basic auth, etc.) and non-sensitive settings in ConfigMap or Deployment env.

## Webhook caller authentication prerequisites

The base Deployment sets `WEBHOOK_AUTH_MODE=bearer` and mounts an externally supplied Secret named `vault-agent-webhook-auth` at `/etc/vault-agent/webhook-auth`. Kustomize does not generate this Secret or its bearer token. The Secret must exist before rollout, and its data key must be named `token`.

List Secret keys without printing credential values:

```bash
kubectl get secret vault-agent-webhook-auth \
  --namespace vault-agent \
  --output go-template='{{range $key, $value := .data}}{{printf "%s\n" $key}}{{end}}'
```

If `token` is missing, create or update the Secret from a controlled file. Keep token literals out of shell history, Kustomize literals, and Git:

```bash
kubectl create secret generic vault-agent-webhook-auth \
  --namespace vault-agent \
  --from-file=token=/secure/path/webhook-bearer-token \
  --dry-run=client \
  --output yaml | kubectl apply --filename -
```

The Secret gives Vault-Agent the expected credential. The API Server must also send `Authorization: Bearer <the same token>` when calling `/mutate`. Kubernetes configures API Server credentials for admission webhooks through the admission controller `kubeConfigFile`. `MutatingWebhookConfiguration.clientConfig` has no bearer token field. Confirm that the control plane platform exposes this configuration before enabling bearer or mTLS authentication. On a managed control plane without that capability, creating the Secret allows the Pod to start but admission requests are still rejected.

References: [Kubernetes Dynamic Admission Control](https://kubernetes.io/docs/reference/access-authn-authz/extensible-admission-controllers/) and [WebhookAdmission Configuration](https://kubernetes.io/docs/reference/config-api/apiserver-webhookadmission.v1/).

The logger uses the zlogger v1.1 strict `ConfigPatch` contract. Invalid values stop the Pod before external clients, workers, or listeners start. The prod overlay writes JSON logs to the console. File logging needs a separate writable volume and rotation plan because the current Deployment does not provide either one.

The base Deployment also sets all six `SECRET_FETCH_*` variables. A logical fetch has a four-second total budget, which stays below the admission webhook's five-second timeout. Vault and AWS each receive their own active limit of 16 and queue limit of 32. Queue saturation rejects new unique fetches immediately, while callers joining an identical in-flight fetch share its result.

## Vault Kubernetes token rotation

Kubernetes auth reads the projected ServiceAccount token during initial login. When a Vault read returns `403`, one leader for the current token generation reads the token file again, creates a new `KubernetesAuth`, and logs in. Concurrent waiters share that result. Each logical fetch permits one authentication recovery and one verification read.

This recovery is reactive. It does not watch the token file or refresh in the background. A read or login failure remains closed, and static Vault token mode does not enter this path.

## Startup readiness

`/readyz` initially returns `503`. The process loads and validates the webhook TLS certificate/key pair, then binds the webhook and operations listeners. It changes readiness to `200` only after both listeners are bound. If the operations bind fails, the process closes the webhook listener and exits without leaving a partially started socket.

Ready means that this process prepared the TLS key pair and acquired both listeners. It does not prove a real TLS handshake, AdmissionReview, Vault/AWS access, Kubernetes API access, or the first Sync Worker pass. A temporary external backend failure does not remove all webhook replicas from Service endpoints.

For startup failures, check Pod logs for `load webhook TLS key pair`, `bind webhook listener`, or `bind operations listener`, then verify the certificate/key mounts and ports 8443 and 8081. Never record certificates, private keys, tokens, or complete AdmissionReview bodies. `/healthz` remains `200` while the process is alive. Shutdown or a server runtime error changes `/readyz` back to `503`.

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

## Graceful termination budget

The base Deployment uses a bounded shutdown sequence:

1. Native `preStop.sleep` waits five seconds for endpoint propagation.
2. `SIGTERM` changes `/readyz` to `503`.
3. HTTP servers, background workers, tracing, and active external fetches share a 30-second cleanup budget.
4. `terminationGracePeriodSeconds: 45` leaves ten seconds for signal delivery and runtime cleanup.

The production image is a Chainguard static image, so the lifecycle hook uses native sleep instead of `exec sleep`. Confirm support in the target cluster with server-side dry-run.

## Safe deployment order

1. Run `make policy-validate` before building or deploying an image.
2. Provide the API Server caller credential through a Kubernetes Secret.
3. Keep `AUTHORIZATION_POLICY_FILE` and `AUTHORIZATION_POLICY_DIR` mutually exclusive. The manifests use `AUTHORIZATION_POLICY_DIR=/app/policy` and reload every 30 seconds.
4. Keep `K8S_NAMESPACE` and the RoleBinding in the same managed namespace. Grant only Secret `get`, `list`, and `update` to Vault-Agent.
5. Confirm webhook traffic uses `443 -> 8443`. Probes and metrics use HTTP port `8081`.

Policy reload publishes a complete validated snapshot. An invalid or empty candidate leaves the last valid generation active. Watch `vault_agent_policy_generation`, `vault_agent_policy_reload_total`, and `vault_agent_policy_last_reload_success_unixtime` across replicas. These generations are process-local counters, so compare convergence trends rather than expecting equal numeric values.

The current policy source is a YAML file or directory mounted into the Pod. Remote policy sources such as Vault or KMS are recorded as future work and are not implemented.
