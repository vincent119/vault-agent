package infra

import (
	"context"
	"fmt"

	"github.com/hashicorp/vault/api/auth/kubernetes"
)

const defaultServiceAccountTokenPath = "/var/run/secrets/kubernetes.io/serviceaccount/token"

type fileVaultKubernetesAuthFactory struct {
	role      string
	authPath  string
	tokenPath string
}

func newFileVaultKubernetesAuthFactory(role, authPath, tokenPath string) vaultKubernetesAuthFactory {
	return &fileVaultKubernetesAuthFactory{
		role:      role,
		authPath:  authPath,
		tokenPath: tokenPath,
	}
}

func (f *fileVaultKubernetesAuthFactory) New(ctx context.Context) (vaultKubernetesAuthenticator, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	authenticator, err := kubernetes.NewKubernetesAuth(
		f.role,
		kubernetes.WithMountPath(f.authPath),
		kubernetes.WithServiceAccountTokenPath(f.tokenPath),
	)
	if err != nil {
		return nil, fmt.Errorf("vault kubernetes authentication initialization failed")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return authenticator, nil
}
