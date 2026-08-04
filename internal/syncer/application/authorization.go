package application

import "vault-agent/internal/syncer/domain"

// AuthorizationOptions 控制 Webhook 與 Sync 的 workload policy enforcement。
type AuthorizationOptions struct {
	Enabled    bool
	Authorizer domain.SecretAuthorizer
}
