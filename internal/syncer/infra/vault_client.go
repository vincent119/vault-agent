package infra

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"

	vault "github.com/hashicorp/vault/api"
	"github.com/vincent119/zlogger"

	"vault-agent/internal/syncer/domain"
)

// VaultClient 實作 domain.SecretFetcher 介面，從 HashiCorp Vault 讀取機密資料。
type VaultClient struct {
	client         *vault.Client
	mountPath      string                     // KV v2 mount 名稱，如 "secret"
	k8sAuthFactory vaultKubernetesAuthFactory // 非 nil 時支援 token 過期後自動重新認證

	authMu          sync.Mutex
	tokenGeneration uint64
	reauth          *vaultReauth
}

type vaultKubernetesAuthenticator interface {
	Login(context.Context, *vault.Client) (*vault.Secret, error)
}

type vaultKubernetesAuthFactory interface {
	New(context.Context) (vaultKubernetesAuthenticator, error)
}

type vaultReauth struct {
	done      chan struct{}
	cancel    context.CancelFunc
	waiters   int
	completed bool
	err       error
}

// NewVaultClient 建立一個連線至指定 Vault 地址的 Client（使用靜態 token）。
// mountPath 為 KV v2 的 mount 名稱（空字串則預設 "secret"）。
func NewVaultClient(address, token, mountPath string) (*VaultClient, error) {
	cfg := vault.DefaultConfig()
	cfg.Address = address
	cfg.MaxRetries = 0

	c, err := vault.NewClient(cfg)
	if err != nil {
		zlogger.Error("vault client create failed", zlogger.String("error.category", "client_initialization_failed"))
		return nil, fmt.Errorf("vault client initialization failed")
	}
	c.SetToken(token)

	if mountPath == "" {
		mountPath = "secret"
	}
	zlogger.Info("vault client created (token auth)", zlogger.String("vault.mount_path", mountPath))
	return &VaultClient{client: c, mountPath: mountPath}, nil
}

// NewVaultClientWithK8sAuth 使用 Kubernetes 認證登入 Vault，取得 token 後建立 Client。
// authPath 為 Vault 內 K8s auth 的 mount 路徑（如 im-devops-eks、kubernetes）；
// role 為 Vault 內對應的 role 名稱（如 vault-agent）。Pod 內預設讀取 ServiceAccount JWT。
func NewVaultClientWithK8sAuth(ctx context.Context, address, mountPath, authPath, role string) (*VaultClient, error) {
	factory := newFileVaultKubernetesAuthFactory(role, authPath, defaultServiceAccountTokenPath)
	return newVaultClientWithK8sAuthFactory(ctx, address, mountPath, factory)
}

func newVaultClientWithK8sAuthFactory(ctx context.Context, address, mountPath string, factory vaultKubernetesAuthFactory) (*VaultClient, error) {
	cfg := vault.DefaultConfig()
	cfg.Address = address
	cfg.MaxRetries = 0

	c, err := vault.NewClient(cfg)
	if err != nil {
		zlogger.Error("vault client create failed", zlogger.String("error.category", "client_initialization_failed"))
		return nil, fmt.Errorf("vault client initialization failed")
	}

	k8sAuth, err := factory.New(ctx)
	if err != nil {
		zlogger.Error("vault kubernetes auth init failed", zlogger.String("error.category", "authentication_initialization_failed"))
		return nil, fmt.Errorf("vault kubernetes authentication initialization failed")
	}

	secret, err := k8sAuth.Login(ctx, c)
	if err != nil {
		zlogger.Error("vault kubernetes login failed", zlogger.String("error.category", "authentication_failed"))
		return nil, fmt.Errorf("vault kubernetes login failed")
	}
	if secret == nil || secret.Auth == nil || secret.Auth.ClientToken == "" {
		zlogger.Error("vault kubernetes login returned empty auth", zlogger.String("error.category", "authentication_response_invalid"))
		return nil, fmt.Errorf("vault kubernetes login: empty auth response")
	}
	c.SetToken(secret.Auth.ClientToken)

	if mountPath == "" {
		mountPath = "secret"
	}
	zlogger.Info("vault client created (kubernetes auth)", zlogger.String("vault.mount_path", mountPath))
	return &VaultClient{client: c, mountPath: mountPath, k8sAuthFactory: factory}, nil
}

// reAuthenticate 使用 Kubernetes auth 重新登入 Vault，並更新 client token generation。
func (vc *VaultClient) reAuthenticate(ctx context.Context) error {
	k8sAuth, err := vc.k8sAuthFactory.New(ctx)
	if err != nil {
		return fmt.Errorf("vault re-authentication initialization failed")
	}
	secret, err := k8sAuth.Login(ctx, vc.client)
	if err != nil {
		return fmt.Errorf("vault re-authentication login failed")
	}
	if secret == nil || secret.Auth == nil || secret.Auth.ClientToken == "" {
		return fmt.Errorf("vault re-authentication response invalid")
	}
	vc.authMu.Lock()
	vc.client.SetToken(secret.Auth.ClientToken)
	vc.tokenGeneration++
	vc.authMu.Unlock()
	zlogger.InfoContext(ctx, "vault re-authentication succeeded")
	return nil
}

func (vc *VaultClient) currentTokenGeneration() uint64 {
	vc.authMu.Lock()
	defer vc.authMu.Unlock()
	return vc.tokenGeneration
}

func (vc *VaultClient) ensureReauthenticated(ctx context.Context, observedGeneration uint64) error {
	vc.authMu.Lock()
	if vc.tokenGeneration != observedGeneration {
		vc.authMu.Unlock()
		return nil
	}
	state := vc.reauth
	if state == nil {
		base := context.WithoutCancel(ctx)
		var authCtx context.Context
		var cancel context.CancelFunc
		if deadline, ok := ctx.Deadline(); ok {
			authCtx, cancel = context.WithDeadline(base, deadline)
		} else {
			authCtx, cancel = context.WithCancel(base)
		}
		state = &vaultReauth{done: make(chan struct{}), cancel: cancel, waiters: 1}
		vc.reauth = state
		go vc.runReauthentication(authCtx, state)
	} else {
		state.waiters++
	}
	vc.authMu.Unlock()

	select {
	case <-ctx.Done():
		vc.releaseReauthWaiter(state)
		return ctx.Err()
	case <-state.done:
		vc.releaseReauthWaiter(state)
		return state.err
	}
}

func (vc *VaultClient) runReauthentication(ctx context.Context, state *vaultReauth) {
	err := vc.reAuthenticate(ctx)
	vc.authMu.Lock()
	state.err = err
	state.completed = true
	if vc.reauth == state {
		vc.reauth = nil
	}
	close(state.done)
	vc.authMu.Unlock()
	state.cancel()
}

func (vc *VaultClient) releaseReauthWaiter(state *vaultReauth) {
	vc.authMu.Lock()
	if state.waiters > 0 {
		state.waiters--
	}
	shouldCancel := state.waiters == 0 && !state.completed
	vc.authMu.Unlock()
	if shouldCancel {
		state.cancel()
	}
}

// isVaultPermissionDenied 判斷 err 是否為 Vault 403 Permission Denied。
func isVaultPermissionDenied(err error) bool {
	var respErr *vault.ResponseError
	return errors.As(err, &respErr) && respErr.StatusCode == http.StatusForbidden
}

func classifyVaultFetchError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if errors.Is(err, vault.ErrSecretNotFound) {
		return domain.ErrSecretNotFound
	}
	var respErr *vault.ResponseError
	if errors.As(err, &respErr) {
		switch respErr.StatusCode {
		case http.StatusNotFound:
			return domain.ErrSecretNotFound
		case http.StatusRequestTimeout, http.StatusPreconditionFailed, http.StatusTooManyRequests,
			http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable,
			http.StatusGatewayTimeout:
			return domain.ErrSecretFetchRetryable
		default:
			return domain.ErrSecretFetchFailed
		}
	}
	var networkErr net.Error
	if errors.As(err, &networkErr) {
		return domain.ErrSecretFetchRetryable
	}
	return domain.ErrSecretFetchFailed
}

// FetchSecret 從 Vault KV v2 讀取機密資料，並僅回傳指定 keys。
// 若 keys 為空則回傳路徑下的全部 key-value pairs。
// 當回應為 403 且使用 Kubernetes auth 時，會自動重新認證後重試一次。
func (vc *VaultClient) FetchSecret(ctx context.Context, path string, keys []string) (map[string]string, error) {
	zlogger.DebugContext(ctx, "fetching secret from vault", zlogger.Int("secret.keys_count", len(keys)))
	generation := vc.currentTokenGeneration()
	secret, err := vc.client.KVv2(vc.mountPath).Get(ctx, path)
	if err != nil && vc.k8sAuthFactory != nil && isVaultPermissionDenied(err) {
		zlogger.WarnContext(ctx, "vault token expired or permission denied, re-authenticating",
			zlogger.String("error.category", "vault_authentication_failed"),
		)
		if reAuthErr := vc.ensureReauthenticated(ctx, generation); reAuthErr != nil {
			zlogger.ErrorContext(ctx, "vault re-authentication failed", zlogger.String("error.category", "secret_fetch_failed"))
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, domain.ErrSecretFetchFailed
		} else {
			secret, err = vc.client.KVv2(vc.mountPath).Get(ctx, path)
		}
	}
	if err != nil {
		zlogger.WarnContext(ctx, "vault fetch secret failed", zlogger.String("error.category", "secret_fetch_failed"))
		return nil, classifyVaultFetchError(ctx, err)
	}
	if secret == nil || secret.Data == nil {
		zlogger.WarnContext(ctx, "vault secret not found", zlogger.String("error.category", "secret_not_found"))
		return nil, domain.ErrSecretNotFound
	}

	result := make(map[string]string)

	if len(keys) == 0 {
		for k, v := range secret.Data {
			if s, ok := v.(string); ok {
				result[k] = s
			}
		}
		return result, nil
	}

	for _, k := range keys {
		v, ok := secret.Data[k]
		if !ok {
			return nil, domain.ErrSecretNotFound
		}
		s, ok := v.(string)
		if !ok {
			return nil, domain.ErrSecretFetchFailed
		}
		result[k] = s
	}

	zlogger.Debug("fetch secret succeeded", zlogger.Int("result_keys", len(result)))
	return result, nil
}
